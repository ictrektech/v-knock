// Package knockconfig defines the relay settings envelope shared by the
// publisher and the device-side FRP client.
package knockconfig

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
)

const envelopeContext = "v-knock/relay-config/v1"

type Relay struct {
	Address string `json:"serverAddr"`
	Port    int    `json:"serverPort"`
	Method  string `json:"auth.method"`
	Token   string `json:"auth.token"`
}

func parseRelay(data []byte) (Relay, error) {
	var relay Relay
	if len(data) > 8192 || json.Unmarshal(data, &relay) != nil ||
		len(relay.Address) > 253 || relay.Address == "" || relay.Port < 1 || relay.Port > 65535 ||
		relay.Method != "token" || relay.Token == "" || strings.ContainsAny(relay.Token, "\r\n") {
		return Relay{}, errors.New("invalid FRP relay configuration")
	}
	return relay, nil
}

func relayCipher(keyText string) (cipher.AEAD, error) {
	key, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(keyText))
	if err != nil || len(key) != 32 {
		return nil, errors.New("relay encryption key must encode 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("cannot initialize relay encryption")
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func Seal(data []byte, keyText string) (string, error) {
	relay, err := parseRelay(data)
	if err != nil {
		return "", err
	}
	normalized, err := json.Marshal(relay)
	if err != nil {
		return "", err
	}
	if len(normalized) > 8192 {
		return "", errors.New("FRP relay configuration is too large")
	}
	aead, err := relayCipher(keyText)
	if err != nil {
		return "", err
	}
	ciphertext := aead.Seal(nil, nil, normalized, []byte(envelopeContext))
	return "v1:" + base64.RawStdEncoding.EncodeToString(ciphertext), nil
}

func Open(envelope, keyText string) (Relay, error) {
	payload, valid := strings.CutPrefix(envelope, "v1:")
	if !valid || len(payload) > 12<<10 {
		return Relay{}, errors.New("invalid relay configuration envelope")
	}
	ciphertext, err := base64.RawStdEncoding.Strict().DecodeString(payload)
	if err != nil {
		return Relay{}, errors.New("invalid relay configuration envelope")
	}
	aead, err := relayCipher(keyText)
	if err != nil {
		return Relay{}, err
	}
	data, err := aead.Open(nil, nil, ciphertext, []byte(envelopeContext))
	if err != nil {
		return Relay{}, errors.New("cannot authenticate relay configuration")
	}
	return parseRelay(data)
}
