package sub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

const knockUUIDFileEnv = "KNOCK_DEVICE_UUID_FILE"

func readKnockDeviceUUID(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(raw))
	parsed, err := uuid.Parse(value)
	if err != nil || parsed.Version() != 4 || parsed.Variant() != uuid.RFC4122 || parsed.String() != value {
		return "", errors.New("invalid V-Knock device UUID")
	}
	return value, nil
}

func enrolledKnockUUID(fallback string) string {
	if tokenFile := knockManagedFile("KNOCK_DEVICE_TOKEN_FILE"); tokenFile != "" {
		if value, err := readKnockDeviceUUID(filepath.Join(filepath.Dir(tokenFile), "enrolled-uuid")); err == nil {
			return value
		}
	}
	if fallback == "" {
		value, _ := readKnockDeviceUUID(os.Getenv(knockUUIDFileEnv))
		return value
	}
	return fallback
}

func ensureKnockDeviceUUID(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("device UUID requires an absolute path in VOS application storage")
	}
	value, err := readKnockDeviceUUID(path)
	if !errors.Is(err, os.ErrNotExist) {
		return value, err
	}
	generated, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".knock-uuid-")
	if err != nil {
		return "", err
	}
	defer os.Remove(temp.Name())
	value = generated.String()
	_, writeErr := io.WriteString(temp, value+"\n")
	if err := errors.Join(writeErr, temp.Sync(), temp.Close()); err != nil {
		return "", err
	}
	if err := os.Link(temp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return readKnockDeviceUUID(path)
		}
		return "", err
	}
	return value, nil
}

func reportKnockDeviceUUID(ctx context.Context, value string) error {
	if value == "" {
		return nil
	}
	body, _ := json.Marshal(map[string]string{"uuid": value})
	return knockRequest(ctx, "PUT", sessionsPath+"/device-identity", bytes.NewReader(body), io.Discard)
}

func knockDeviceUUIDCommand() *cobra.Command {
	return &cobra.Command{
		Use: "device-uuid", Short: "Read or initialize the VOS app's persistent device UUID", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			value, err := ensureKnockDeviceUUID(os.Getenv(knockUUIDFileEnv))
			if err == nil {
				_, err = io.WriteString(cmd.OutOrStdout(), value+"\n")
			}
			return err
		},
	}
}

func knockRegisterDeviceCommand() *cobra.Command {
	return &cobra.Command{
		Use: "register-device", Short: "Report the persistent device UUID using the enrolled credential", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if value := enrolledKnockUUID(""); value != "" {
				return reportKnockDeviceUUID(cmd.Context(), value)
			}
			value, err := ensureKnockDeviceUUID(os.Getenv(knockUUIDFileEnv))
			if err != nil {
				return err
			}
			return reportKnockDeviceUUID(cmd.Context(), value)
		},
	}
}
