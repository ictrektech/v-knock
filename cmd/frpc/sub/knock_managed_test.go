package sub

import (
	"os"
	"path/filepath"
	"testing"
)

// The platform writes the managed credentials when it installs the
// application. A platform restart empties its memory disk, so the application
// has to keep its own copy and fall back to it.
func TestKnockManagedCredentialsSurviveThePlatformRestart(t *testing.T) {
	managed := filepath.Join(t.TempDir(), "managed")
	backup := filepath.Join(t.TempDir(), "backup")
	if err := os.MkdirAll(managed, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(knockManagedBackupDirEnv, backup)
	t.Setenv("KNOCK_DEVICE_TOKEN_FILE", filepath.Join(managed, "device-token"))
	t.Setenv("KNOCK_API_URL_FILE", filepath.Join(managed, "control-url"))
	t.Setenv("KNOCK_API_CA_FILE", filepath.Join(managed, "control-ca.pem"))
	t.Setenv("KNOCK_CONFIG_KEY_FILE", filepath.Join(managed, "config-key"))
	files := map[string]string{
		"device-token":   "token",
		"control-url":    "https://127.0.0.1:28443",
		"control-ca.pem": "certificate",
		"config-key":     "key",
		"enrolled-uuid":  "f81d4fae-7dec-4a0e-a765-00a0c91e6bf6",
	}
	for name, value := range files {
		if err := os.WriteFile(filepath.Join(managed, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	syncKnockManagedCredentials()

	// The platform recreated its memory disk, so the managed files are gone.
	for name := range files {
		if err := os.Remove(filepath.Join(managed, name)); err != nil {
			t.Fatal(err)
		}
	}
	resolved := knockManagedFile("KNOCK_DEVICE_TOKEN_FILE")
	if resolved != filepath.Join(backup, "device-token") {
		t.Fatalf("the application must read the copy in the data volume: %s", resolved)
	}
	raw, err := os.ReadFile(resolved)
	if err != nil || string(raw) != "token" {
		t.Fatalf("the copy must hold the credential: %q %v", string(raw), err)
	}
	if url := knockManagedFile("KNOCK_API_URL_FILE"); url != filepath.Join(backup, "control-url") {
		t.Fatalf("the control URL must come from the copy: %s", url)
	}
	// The enrolled UUID is stored beside the token and travels with it.
	uuid, err := readKnockDeviceUUID(filepath.Join(filepath.Dir(knockManagedFile("KNOCK_DEVICE_TOKEN_FILE")), "enrolled-uuid"))
	if err != nil || uuid != "f81d4fae-7dec-4a0e-a765-00a0c91e6bf6" {
		t.Fatalf("the enrolled UUID must come from the copy: %q %v", uuid, err)
	}
}

func TestKnockManagedCredentialsStayUnprovisionedWithoutACopy(t *testing.T) {
	managed := filepath.Join(t.TempDir(), "managed")
	if err := os.MkdirAll(managed, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(knockManagedBackupDirEnv, filepath.Join(t.TempDir(), "backup"))
	path := filepath.Join(managed, "device-token")
	t.Setenv("KNOCK_DEVICE_TOKEN_FILE", path)
	if resolved := knockManagedFile("KNOCK_DEVICE_TOKEN_FILE"); resolved != path {
		t.Fatalf("a credential that never arrived must stay unprovisioned: %s", resolved)
	}
	if err := os.WriteFile(path, []byte("  \n"), 0600); err != nil {
		t.Fatal(err)
	}
	if resolved := knockManagedFile("KNOCK_DEVICE_TOKEN_FILE"); resolved != path {
		t.Fatalf("a blank credential must stay unprovisioned: %s", resolved)
	}
}
