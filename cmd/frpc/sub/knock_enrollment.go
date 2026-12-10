package sub

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

// enrollKnockDevice is called by the trusted host bootstrap. The enrollment
// grant is transient. The device credential survives retries and reboots.
func enrollKnockDevice(ctx context.Context, deviceUUID, credentialPath, grant string) error {
	token, err := ensureKnockCredential(credentialPath)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"uuid": deviceUUID, "device_token": token})
	if err != nil {
		return err
	}
	return knockRequestWithCredential(ctx, "PUT", sessionsPath+"/device-enrollment", bytes.NewReader(body), io.Discard, grant)
}

func isKnockEnrollmentCredential(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil && strings.ToLower(value) == value
}

func readKnockCredential(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 65 {
		return "", errors.New("invalid V-Knock enrollment credential file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	token := strings.TrimSuffix(string(raw), "\n")
	if !isKnockEnrollmentCredential(token) {
		return "", errors.New("invalid V-Knock enrollment credential")
	}
	return token, nil
}

func ensureKnockCredential(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("device enrollment credentials require an absolute persistent path")
	}
	token, err := readKnockCredential(path)
	if !errors.Is(err, os.ErrNotExist) {
		return token, err
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	token = hex.EncodeToString(random)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".knock-credential-")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := io.WriteString(tmp, token+"\n")
	if err := errors.Join(writeErr, tmp.Sync(), tmp.Close()); err != nil {
		return "", err
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return readKnockCredential(path)
		}
		return "", err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return token, errors.Join(dir.Sync(), dir.Close())
}

func knockEnrollDeviceCommand() *cobra.Command {
	return &cobra.Command{
		Use: "enroll-device", Short: "Enroll the persistent UUID using a trusted host bootstrap", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			grant, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 66))
			if err != nil {
				return err
			}
			token := strings.TrimSuffix(string(grant), "\n")
			if !isKnockEnrollmentCredential(token) {
				return errors.New("trusted enrollment grant is missing or invalid")
			}
			device, err := ensureKnockDeviceUUID(os.Getenv(knockUUIDFileEnv))
			if err != nil {
				return err
			}
			return enrollKnockDevice(cmd.Context(), device, os.Getenv("KNOCK_ENROLLMENT_CREDENTIAL_PATH"), token)
		},
	}
}

func knockSelfEnrollDeviceCommand() *cobra.Command {
	return &cobra.Command{
		Use: "self-enroll-device", Short: "Register a device using a locally generated credential", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			token, err := ensureKnockCredential(os.Getenv("KNOCK_ENROLLMENT_CREDENTIAL_PATH"))
			if err != nil {
				return err
			}
			return knockRequestWithCredential(cmd.Context(), "PUT", sessionsPath+"/device-self-enrollment", nil, cmd.OutOrStdout(), token)
		},
	}
}
