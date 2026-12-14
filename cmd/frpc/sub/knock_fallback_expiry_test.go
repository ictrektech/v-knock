package sub

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A host that runs an OpenSSH release older than 9.2 does not understand a
// UTC expiry time and drops the whole entry, so the application writes the
// expiry in the host's own time zone instead.
func TestKnockFallbackExpiryUsesTheHostFormat(t *testing.T) {
	for _, test := range []struct {
		version string
		utc     bool
	}{
		{version: "SSH-2.0-OpenSSH_8.9p1 Ubuntu-3ubuntu0.10"},
		{version: "SSH-2.0-OpenSSH_9.1p1 Debian-3+deb12u1"},
		{version: "SSH-2.0-OpenSSH_9.2p1 Ubuntu-2ubuntu8", utc: true},
		{version: "SSH-2.0-OpenSSH_9.6p1 Ubuntu-3ubuntu13.16", utc: true},
		{version: "SSH-2.0-OpenSSH_10.0p1", utc: true},
		{version: "SSH-2.0-Go", utc: true},
	} {
		if got := knockFallbackUTCExpiry(test.version); got != test.utc {
			t.Fatalf("%s: expected UTC=%v, got %v", test.version, test.utc, got)
		}
	}
}

func TestKnockFallbackTimeZoneOffset(t *testing.T) {
	for _, test := range []struct {
		value string
		want  int
		ok    bool
	}{
		{value: "+0800", want: 8 * 3600, ok: true},
		{value: "+0530", want: 5*3600 + 30*60, ok: true},
		{value: "-0700", want: -7 * 3600, ok: true},
		{value: "0000", ok: false},
		{value: "+080", ok: false},
	} {
		got, err := knockFallbackTimeZone(test.value)
		if (err == nil) != test.ok {
			t.Fatalf("%s: unexpected error state: %v", test.value, err)
		}
		if test.ok && got != test.want {
			t.Fatalf("%s: expected %d, got %d", test.value, test.want, got)
		}
	}
}

// The host reports its own clock, so an older service receives an expiry it
// can read.
func TestKnockFallbackInstallsAHostTimeExpiryOnAnOlderService(t *testing.T) {
	home := t.TempDir()
	keys := filepath.Join(home, ".ssh", "authorized_keys")
	if err := os.MkdirAll(filepath.Dir(keys), 0700); err != nil {
		t.Fatal(err)
	}
	target := startKnockFallbackKeyHostVersion(t, "ictrek", "secret", home, "SSH-2.0-OpenSSH_8.9p1")
	account := knockFallbackAccount{name: "ictrek", password: "secret"}
	id := strings.Repeat("c", 32)
	expiry := time.Now().Add(30 * time.Minute)
	cleanup, err := knockFallbackInstallKey(t.Context(), target, account, id, knockFallbackTestKey(t), expiry)
	if err != nil {
		t.Fatalf("install the session key: %v", err)
	}
	raw, err := os.ReadFile(keys)
	if err != nil {
		t.Fatal(err)
	}
	entry := strings.TrimSpace(string(raw))
	if strings.Contains(entry, "Z\"") {
		t.Fatalf("an older service must not receive a UTC expiry: %q", entry)
	}
	if !strings.Contains(entry, "expiry-time=\"") {
		t.Fatalf("the session entry must expire: %q", entry)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("withdraw the session key: %v", err)
	}
}
