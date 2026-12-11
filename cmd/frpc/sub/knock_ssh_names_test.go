package sub

import (
	"regexp"
	"testing"
)

func TestKnockSessionNames(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	for _, test := range []struct {
		fallback     bool
		sessionRelay bool
		wantName     string
		wantClient   string
	}{
		{false, true, "knock-" + id, "knock-session-" + id},
		{true, true, "knock-" + id, "knock-session-" + id},
		{true, false, "knock-fallback-" + id, "knock-fallback-" + id},
		{false, false, "knock-" + id, "knock-" + id},
	} {
		name, client := knockSessionNames(id, test.fallback, test.sessionRelay)
		if name != test.wantName || client != test.wantClient {
			t.Fatalf("got %q/%q, want %q/%q", name, client, test.wantName, test.wantClient)
		}
	}
}

// The relay only recognises a leased support proxy by its name.
func TestKnockSessionNamesMatchTheRelayLeasePattern(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	pattern := regexp.MustCompile(`(^|\.)knock-[a-f0-9]{32}(-web)?$`)
	name, _ := knockSessionNames(id, true, true)
	if !pattern.MatchString(name) {
		t.Fatalf("the leased fallback proxy %q does not match the relay pattern", name)
	}
}
