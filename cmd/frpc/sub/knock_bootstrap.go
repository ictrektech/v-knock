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
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

// A device that never ran the V-Knock host installer has no platform managed
// credentials. The platform writes them only when it installs the application
// with the privileged bootstrap container, and that container is exactly what
// the isolated installation drops. The application therefore provisions
// itself: it generates a device credential, registers it with the control
// service and keeps the result in its own data volume. The device needs no
// host service, no host privilege and no shared secret to be reachable.

const (
	knockBootstrapControlURLEnv = "KNOCK_BOOTSTRAP_CONTROL_URL"
	knockBootstrapControlIPEnv  = "KNOCK_BOOTSTRAP_CONTROL_IP"
	// A device that starts without a network connection retries until the
	// control service answers.
	knockBootstrapRetryInterval = 15 * time.Second
)

// knockBootstrapState reports what a provisioning attempt achieved.
type knockBootstrapState struct {
	// DeviceID is the identity the control service assigned. It is empty
	// when the platform provisioned the device instead.
	DeviceID string
	// Provisioned reports that the device can reach the control service.
	Provisioned bool
}

// knockBootstrapEnabled reports whether the application may provision itself.
func knockBootstrapEnabled() bool {
	return strings.TrimSpace(os.Getenv(knockBootstrapControlURLEnv)) != ""
}

// bootstrapKnockDevice provisions the device when the platform did not. It
// is safe to call repeatedly: a device that is already provisioned keeps its
// credential and its identity.
func bootstrapKnockDevice(ctx context.Context) (knockBootstrapState, error) {
	if !knockBootstrapEnabled() {
		return knockBootstrapState{Provisioned: true}, nil
	}
	controlURL := strings.TrimSpace(os.Getenv(knockBootstrapControlURLEnv))
	managedURL := strings.TrimSpace(os.Getenv("KNOCK_API_URL_FILE"))
	managedToken := strings.TrimSpace(os.Getenv("KNOCK_DEVICE_TOKEN_FILE"))
	if managedURL == "" || managedToken == "" {
		return knockBootstrapState{}, errors.New("the control service is not configured")
	}
	if !knockManagedEmpty(managedToken) {
		// The platform delivered the credential, so the device is enrolled
		// already and nothing may replace it.
		return knockBootstrapState{Provisioned: true}, nil
	}
	// The application keeps its copy of the managed files in the data
	// volume, because the platform delivers them only once.
	urlFile := knockManagedBackup(managedURL)
	tokenFile := knockManagedBackup(managedToken)
	if urlFile == "" || tokenFile == "" {
		return knockBootstrapState{}, errors.New("the device credentials have no location")
	}
	for _, dir := range []string{filepath.Dir(urlFile), filepath.Dir(tokenFile)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return knockBootstrapState{}, err
		}
	}
	if err := writeKnockBootstrapFile(urlFile, controlURL); err != nil {
		return knockBootstrapState{}, err
	}
	// The pinned address keeps the request on the configured control host
	// even when the device cannot resolve its name.
	if address := strings.TrimSpace(os.Getenv(knockBootstrapControlIPEnv)); address != "" {
		if err := writeKnockBootstrapFile(filepath.Join(filepath.Dir(urlFile), "control-ip"), address); err != nil {
			return knockBootstrapState{}, err
		}
	}
	credential, err := knockBootstrapCredential(tokenFile)
	if err != nil {
		return knockBootstrapState{}, err
	}
	deviceID, err := knockBootstrapRegister(ctx, credential)
	if err != nil {
		return knockBootstrapState{}, err
	}
	// The enrolled identity travels with the credential, so the console and
	// the application name the same device after a restart.
	if err := writeKnockBootstrapFile(filepath.Join(filepath.Dir(tokenFile), "enrolled-uuid"), deviceID); err != nil {
		return knockBootstrapState{}, err
	}
	if err := knockBootstrapRecordDeviceUUID(deviceID); err != nil {
		return knockBootstrapState{}, err
	}
	if err := reportKnockDeviceUUID(ctx, deviceID); err != nil {
		return knockBootstrapState{}, err
	}
	return knockBootstrapState{DeviceID: deviceID, Provisioned: true}, nil
}

// knockBootstrapCredential returns the device credential and creates it when
// the device has none. The credential is the device's own secret: it proves
// the device identity to the control service and authenticates every later
// request.
func knockBootstrapCredential(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		value := strings.TrimSpace(string(raw))
		if isKnockEnrollmentCredential(value) {
			return value, nil
		}
		if value != "" {
			return "", errors.New("the device credential is not usable")
		}
		// An empty placeholder is replaced by a real credential.
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	credential := hex.EncodeToString(random)
	if err := writeKnockBootstrapFile(path, credential); err != nil {
		return "", err
	}
	return credential, nil
}

// knockBootstrapRegister registers the credential with the control service
// and returns the identity the service assigned to it.
func knockBootstrapRegister(ctx context.Context, credential string) (string, error) {
	var response bytes.Buffer
	if err := knockRequestWithCredential(ctx, "PUT", sessionsPath+"/device-self-enrollment", nil, &response, credential); err != nil {
		return "", err
	}
	var enrolled struct {
		UUID string `json:"uuid"`
	}
	if json.Unmarshal(response.Bytes(), &enrolled) != nil || !validKnockDeviceUUID(enrolled.UUID) {
		return "", errors.New("the control service returned an invalid device identity")
	}
	return enrolled.UUID, nil
}

// knockBootstrapRecordDeviceUUID keeps the device identity in the local
// storage as well, so a restarted application names the device without
// asking the control service first.
func knockBootstrapRecordDeviceUUID(deviceID string) error {
	path := strings.TrimSpace(os.Getenv(knockUUIDFileEnv))
	if path == "" || !filepath.IsAbs(path) {
		return nil
	}
	if _, err := readKnockDeviceUUID(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeKnockBootstrapFile(path, deviceID)
}

// validKnockDeviceUUID reports whether a value is a device identity the
// control service can accept.
func validKnockDeviceUUID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed.Version() == 4 && parsed.Variant() == uuid.RFC4122 && parsed.String() == value
}

// writeKnockBootstrapFile stores a device file next to its replacement, so a
// reader never sees a half-written value.
func writeKnockBootstrapFile(path, value string) error {
	if !filepath.IsAbs(path) {
		return errors.New("a device file requires an absolute path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".knock-bootstrap-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if err := temporary.Chmod(0600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := io.WriteString(temporary, value+"\n"); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

// knockBootstrapWorker retries the provisioning until it succeeds, so a
// device that started without a network connection still becomes reachable.
func knockBootstrapWorker(ctx context.Context) {
	for {
		if state, err := bootstrapKnockDevice(ctx); err == nil && state.Provisioned {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(knockBootstrapRetryInterval):
		}
	}
}

func knockBootstrapDeviceCommand() *cobra.Command {
	return &cobra.Command{
		Use: "bootstrap-device", Short: "Register this device with the control service", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			state, err := bootstrapKnockDevice(cmd.Context())
			if err != nil {
				return err
			}
			if state.DeviceID == "" {
				_, err = io.WriteString(cmd.OutOrStdout(), "provisioned\n")
				return err
			}
			_, err = io.WriteString(cmd.OutOrStdout(), state.DeviceID+"\n")
			return err
		},
	}
}
