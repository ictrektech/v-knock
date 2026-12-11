package sub

import (
	"path/filepath"
	"testing"
)

func TestCheckKnockHostRelayForAutomaticEnrollment(t *testing.T) {
	t.Setenv("KNOCK_RELAY_OVERRIDE_FILE", "")
	t.Setenv("KNOCK_RELAY_CONFIG_FILE", filepath.Join(t.TempDir(), "relay.toml"))
	t.Setenv("KNOCK_ENCRYPTED_RELAY_CONFIG", "v1:unused")
	t.Setenv("KNOCK_CONFIG_KEY_FILE", "")
	t.Setenv("KNOCK_SESSION_RELAY", "1")
	if err := checkKnockHostRelay(); err != nil {
		t.Fatalf("session relay should be resolved only after approval: %v", err)
	}
	t.Setenv("KNOCK_SESSION_RELAY", "")
	if err := checkKnockHostRelay(); err == nil {
		t.Fatal("expected legacy relay validation to reject a missing config key")
	}
}
