package sub

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// The platform delivers the control service credentials into a managed
// directory that lives in the platform's own memory disk. A platform restart
// recreates that disk empty, and the platform only writes the files when it
// installs the application, so the device would lose the support service
// until the next install. The application keeps a copy in its own data
// volume and falls back to it when the managed files are gone.

const knockManagedBackupDirEnv = "KNOCK_MANAGED_BACKUP_DIR"

// knockManagedEnv lists the platform credentials the application reads. They
// all live in the same managed directory.
var knockManagedEnv = []string{
	"KNOCK_API_URL_FILE",
	"KNOCK_API_CA_FILE",
	"KNOCK_DEVICE_TOKEN_FILE",
	"KNOCK_CONFIG_KEY_FILE",
}

// knockManagedFile returns the file to read for a platform credential. It
// prefers the managed file and falls back to the copy in the data volume.
func knockManagedFile(env string) string {
	path := strings.TrimSpace(os.Getenv(env))
	if path == "" {
		return ""
	}
	if !knockManagedEmpty(path) {
		backup := knockManagedBackup(path)
		if backup != "" && knockManagedEmpty(backup) {
			// The platform delivered the credentials after the last copy.
			_ = syncKnockManagedBackup(path)
		}
		return path
	}
	backup := knockManagedBackup(path)
	if backup != "" && !knockManagedEmpty(backup) {
		return backup
	}
	return path
}

// knockManagedEmpty reports whether a credential file is missing or blank.
func knockManagedEmpty(path string) bool {
	raw, err := os.ReadFile(path)
	return err != nil || len(strings.TrimSpace(string(raw))) == 0
}

// knockManagedBackup returns the path of the copy in the data volume.
func knockManagedBackup(path string) string {
	name := filepath.Base(path)
	if name == "" || name == "." || name == string(filepath.Separator) {
		return ""
	}
	dir := strings.TrimSpace(os.Getenv(knockManagedBackupDirEnv))
	if dir == "" {
		dir = "/state/knock-managed"
	}
	return filepath.Join(dir, name)
}

// knockManagedDir returns the directory the platform delivers the
// credentials into.
func knockManagedDir() string {
	for _, env := range knockManagedEnv {
		if path := strings.TrimSpace(os.Getenv(env)); path != "" {
			return filepath.Dir(path)
		}
	}
	return ""
}

// syncKnockManagedCredentials copies the platform credentials into the data
// volume so the device keeps the support service after a platform restart.
func syncKnockManagedCredentials() {
	dir := knockManagedDir()
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Info("Knock managed credentials are unavailable", "reason", err.Error())
		}
		return
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		if err := syncKnockManagedBackup(filepath.Join(dir, entry.Name())); err != nil {
			slog.Info("Knock managed credential copy failed", "file", entry.Name(), "reason", err.Error())
		}
	}
}

// syncKnockManagedBackup writes a copy of a managed credential into the data
// volume.
func syncKnockManagedBackup(path string) error {
	backup := knockManagedBackup(path)
	if backup == "" {
		return errors.New("the managed credential has no name")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return errors.New("the managed credential is empty")
	}
	if err := os.MkdirAll(filepath.Dir(backup), 0700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(backup), ".knock-managed-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if err := temporary.Chmod(0600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(raw); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), backup)
}
