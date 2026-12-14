package sub

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A device without the host installer has no platform credentials. The
// application registers itself with the control service and keeps the
// credential in its own data volume.
func TestKnockBootstrapProvisionsADeviceWithoutTheHostInstaller(t *testing.T) {
	const device = "ea16d772-b872-4ffa-8190-697311041f3e"
	managed := filepath.Join(t.TempDir(), "managed")
	backup := filepath.Join(t.TempDir(), "backup")
	state := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(managed, 0700); err != nil {
		t.Fatal(err)
	}
	var registrations, identities int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		credential := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch r.URL.Path {
		case sessionsPath + "/device-self-enrollment":
			registrations++
			if !isKnockEnrollmentCredential(credential) {
				t.Error("the registration did not use the device credential")
			}
			_, _ = io.WriteString(w, `{"uuid":"`+device+`"}`)
		case sessionsPath + "/device-identity":
			identities++
			if !isKnockEnrollmentCredential(credential) {
				t.Error("the identity report did not use the device credential")
			}
			var body struct {
				UUID string `json:"uuid"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.UUID != device {
				t.Errorf("unexpected identity report: %v", err)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	t.Setenv(knockBootstrapControlURLEnv, server.URL)
	t.Setenv(knockBootstrapControlIPEnv, "203.0.113.7")
	t.Setenv(knockManagedBackupDirEnv, backup)
	t.Setenv("KNOCK_API_URL_FILE", filepath.Join(managed, "control-url"))
	t.Setenv("KNOCK_DEVICE_TOKEN_FILE", filepath.Join(managed, "device-token"))
	t.Setenv("KNOCK_DEVICE_UUID_FILE", filepath.Join(state, "device-uuid"))

	state2, err := bootstrapKnockDevice(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if state2.DeviceID != device || !state2.Provisioned {
		t.Fatalf("unexpected provisioning state: %+v", state2)
	}
	credential, err := os.ReadFile(filepath.Join(backup, "device-token"))
	if err != nil || !isKnockEnrollmentCredential(strings.TrimSpace(string(credential))) {
		t.Fatalf("the device credential must live in the data volume: %v", err)
	}
	if info, err := os.Stat(filepath.Join(backup, "device-token")); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("the device credential must be private: %v", err)
	}
	if url, err := os.ReadFile(filepath.Join(backup, "control-url")); err != nil || strings.TrimSpace(string(url)) != server.URL {
		t.Fatalf("the control address must live in the data volume: %v", err)
	}
	if address, err := os.ReadFile(filepath.Join(backup, "control-ip")); err != nil || strings.TrimSpace(string(address)) != "203.0.113.7" {
		t.Fatalf("the pinned control address must live in the data volume: %v", err)
	}
	if enrolled, err := os.ReadFile(filepath.Join(backup, "enrolled-uuid")); err != nil || strings.TrimSpace(string(enrolled)) != device {
		t.Fatalf("the enrolled identity must live beside the credential: %v", err)
	}
	if local, err := os.ReadFile(filepath.Join(state, "device-uuid")); err != nil || strings.TrimSpace(string(local)) != device {
		t.Fatalf("the device identity must live in the local storage: %v", err)
	}
	if registrations != 1 || identities != 1 {
		t.Fatalf("unexpected registrations: %d identities: %d", registrations, identities)
	}

	// A second attempt keeps the credential and reports the same identity.
	again, err := bootstrapKnockDevice(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if again.DeviceID != device {
		t.Fatalf("the device identity changed: %+v", again)
	}
	kept, err := os.ReadFile(filepath.Join(backup, "device-token"))
	if err != nil || string(kept) != string(credential) {
		t.Fatal("the provisioning replaced the device credential")
	}
}

// The platform delivers the credential when it installs the application with
// the host helper. The application must keep it.
func TestKnockBootstrapKeepsThePlatformCredential(t *testing.T) {
	managed := filepath.Join(t.TempDir(), "managed")
	backup := filepath.Join(t.TempDir(), "backup")
	if err := os.MkdirAll(managed, 0700); err != nil {
		t.Fatal(err)
	}
	platform := strings.Repeat("b", 64)
	token := filepath.Join(managed, "device-token")
	if err := os.WriteFile(token, []byte(platform), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(knockBootstrapControlURLEnv, "https://control.example.com")
	t.Setenv(knockManagedBackupDirEnv, backup)
	t.Setenv("KNOCK_API_URL_FILE", filepath.Join(managed, "control-url"))
	t.Setenv("KNOCK_DEVICE_TOKEN_FILE", token)

	result, err := bootstrapKnockDevice(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if result.DeviceID != "" || !result.Provisioned {
		t.Fatalf("a provisioned device needs no identity: %+v", result)
	}
	raw, err := os.ReadFile(token)
	if err != nil || strings.TrimSpace(string(raw)) != platform {
		t.Fatal("the provisioning replaced the platform credential")
	}
	if _, err := os.Stat(filepath.Join(backup, "device-token")); err == nil {
		t.Fatal("the provisioning created a second credential")
	}
}

// A credential that the application cannot use must not be replaced, because
// the control service would know a different device.
func TestKnockBootstrapRefusesAnUnusableCredential(t *testing.T) {
	managed := filepath.Join(t.TempDir(), "managed")
	backup := filepath.Join(t.TempDir(), "backup")
	if err := os.MkdirAll(managed, 0700); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(backup, "device-token")
	if err := os.MkdirAll(backup, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("not-a-credential"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(knockBootstrapControlURLEnv, "https://control.example.com")
	t.Setenv(knockManagedBackupDirEnv, backup)
	t.Setenv("KNOCK_API_URL_FILE", filepath.Join(managed, "control-url"))
	t.Setenv("KNOCK_DEVICE_TOKEN_FILE", filepath.Join(managed, "device-token"))

	if _, err := bootstrapKnockDevice(t.Context()); err == nil {
		t.Fatal("an unusable credential must not be accepted")
	}
	raw, err := os.ReadFile(token)
	if err != nil || strings.TrimSpace(string(raw)) != "not-a-credential" {
		t.Fatal("the provisioning replaced an unusable credential")
	}
}
