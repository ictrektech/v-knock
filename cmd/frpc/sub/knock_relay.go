package sub

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/fatedier/frp/internal/knockconfig"
	"github.com/fatedier/frp/pkg/config"
	v1 "github.com/fatedier/frp/pkg/config/v1"
)

var relayLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func knockRelayCommand() *cobra.Command {
	group := &cobra.Command{Use: "relay", Short: "Manage the write-only relay override"}
	group.AddCommand(&cobra.Command{
		Use: "status", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, custom, err := knockRelayFile()
			if err != nil {
				return err
			}
			mode := "default"
			if custom {
				mode = "custom"
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"mode": mode})
		},
	}, &cobra.Command{
		Use: "set", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path, err := overridePath()
			if err != nil {
				return err
			}
			return setRelayOverride(cmd.InOrStdin(), path)
		},
	}, &cobra.Command{
		Use: "reset", Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			path, err := overridePath()
			if err != nil {
				return err
			}
			if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return errors.New("cannot clear relay override")
			}
			return nil
		},
	})
	return group
}

func overridePath() (string, error) {
	path := os.Getenv("KNOCK_RELAY_OVERRIDE_FILE")
	if !filepath.IsAbs(path) || filepath.Ext(path) != ".json" {
		return "", errors.New("advanced relay settings require an absolute JSON override path")
	}
	return path, nil
}

func setRelayOverride(input io.Reader, path string) error {
	var req struct {
		Host  string `json:"host"`
		Port  int    `json:"port"`
		Token string `json:"token"`
	}
	data, err := io.ReadAll(io.LimitReader(input, 8193))
	if err != nil || len(data) > 8192 {
		return errors.New("invalid relay settings")
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF ||
		!validRelayHost(req.Host) || req.Port < 1 || req.Port > 65535 ||
		req.Token == "" || strings.ContainsAny(req.Token, "\r\n") {
		return errors.New("invalid relay settings")
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".knock-relay-*")
	if err != nil {
		return errors.New("cannot save relay override")
	}
	defer os.Remove(file.Name())
	cfg := v1.ClientCommonConfig{
		ServerAddr: req.Host,
		ServerPort: req.Port,
		Auth:       v1.AuthClientConfig{Method: v1.AuthMethodToken, Token: req.Token},
	}
	writeErr := json.NewEncoder(file).Encode(cfg)
	if errors.Join(writeErr, file.Close()) != nil || os.Rename(file.Name(), path) != nil {
		return errors.New("cannot save relay override")
	}
	return nil
}

func validRelayHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == ""
	}
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !relayLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func knockRelayFile() (string, bool, error) {
	if os.Getenv("KNOCK_RELAY_OVERRIDE_FILE") != "" {
		path, err := overridePath()
		if err != nil {
			return "", false, err
		}
		if _, err := os.Stat(path); err == nil {
			return path, true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", false, fmt.Errorf("cannot open advanced relay override")
		}
	}
	if path := os.Getenv("KNOCK_RELAY_CONFIG_FILE"); path != "" {
		return path, false, nil
	}
	return cfgFile, false, nil
}

// loadKnockRelay passes encrypted defaults directly to frpc in memory.
func loadKnockRelay() (*v1.ClientCommonConfig, bool, error) {
	path, custom, err := knockRelayFile()
	if err != nil {
		return nil, false, err
	}
	sealed := os.Getenv("KNOCK_ENCRYPTED_RELAY_CONFIG")
	if sealed != "" && !custom {
		relay, err := openManagedRelay(sealed)
		return relay, false, err
	}
	cfg, err := config.LoadClientConfigResult(path, strictConfigMode)
	if err != nil {
		return nil, custom, err
	}
	return cfg.Common, custom, nil
}

func openManagedRelay(sealed string) (*v1.ClientCommonConfig, error) {
	keyPath := knockManagedFile("KNOCK_CONFIG_KEY_FILE")
	if !filepath.IsAbs(keyPath) {
		return nil, errors.New("VOS runtime relay key is not configured")
	}
	file, err := os.Open(keyPath)
	if err != nil {
		return nil, errors.New("VOS runtime relay key is unavailable")
	}
	defer file.Close()
	key, err := io.ReadAll(io.LimitReader(file, 129))
	if err != nil || len(key) > 128 {
		return nil, errors.New("cannot read the VOS runtime relay key")
	}
	relay, err := knockconfig.Open(sealed, string(key))
	if err != nil {
		return nil, err
	}
	if !validRelayHost(relay.Address) {
		return nil, errors.New("invalid FRP relay address")
	}
	return &v1.ClientCommonConfig{
		ServerAddr: relay.Address,
		ServerPort: relay.Port,
		Auth:       v1.AuthClientConfig{Method: v1.AuthMethodToken, Token: relay.Token},
	}, nil
}
