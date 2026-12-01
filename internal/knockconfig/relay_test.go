package knockconfig

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func TestRelayEnvelope(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	wrongKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	plaintext := []byte(`{"serverAddr":"relay.example.test","serverPort":7000,"auth.method":"token","auth.token":"synthetic-token"}`)
	first, err := Seal(plaintext, key)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Seal(plaintext, key)
	if err != nil || first == second {
		t.Fatal("each envelope must use a fresh nonce")
	}
	if strings.Contains(first, "synthetic-token") || strings.Contains(first, "relay.example.test") {
		t.Fatal("the envelope contains cleartext relay settings")
	}
	relay, err := Open(first, key)
	if err != nil || relay.Address != "relay.example.test" || relay.Port != 7000 || relay.Token != "synthetic-token" {
		t.Fatal("opening the authenticated envelope did not restore the configuration")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(first, "v1:"))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	tampered := "v1:" + base64.RawStdEncoding.EncodeToString(raw)
	for _, attempt := range []struct{ envelope, key string }{{first, wrongKey}, {tampered, key}, {"v1:", key}, {first, ""}} {
		if _, err := Open(attempt.envelope, attempt.key); err == nil {
			t.Fatal("unauthenticated data was accepted")
		}
	}
}
