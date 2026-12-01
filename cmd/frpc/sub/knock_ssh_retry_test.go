package sub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

func TestEstablishedKnockSSHRetryBudget(t *testing.T) {
	started := time.Unix(1000, 0)
	heartbeat := started.Add(35 * time.Second)
	tests := []struct {
		elapsed time.Duration
		err     error
		retry   bool
	}{
		{time.Second, context.DeadlineExceeded, true},
		{2 * time.Second, knockStatusError(http.StatusServiceUnavailable), true},
		{3 * time.Second, knockStatusError(http.StatusTooManyRequests), true},
		{time.Second, nil, true}, // FRP has temporarily stopped reporting its ports.
		{time.Second, knockStatusError(http.StatusConflict), false},
		{time.Second, knockStatusError(http.StatusUnauthorized), false},
		{time.Second, errKnockSessionUnavailable, false},
		{knockSSHHeartbeatGrace, context.DeadlineExceeded, false},
	}
	for _, test := range tests {
		if got := canRetryKnockSSH(heartbeat.Add(test.elapsed), started, heartbeat, test.err); got != test.retry {
			t.Errorf("elapsed %s, error %v: retry = %t, want %t", test.elapsed, test.err, got, test.retry)
		}
	}
	if canRetryKnockSSH(started.Add(knockSSHReadyWait), started, time.Time{}, nil) {
		t.Fatal("a new session must stop retrying after its setup budget")
	}
}

func TestKnockHeartbeatSurvivesTemporaryControlFailure(t *testing.T) {
	var requests atomic.Int32
	const id = "0123456789abcdef0123456789abcdef"
	controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != sessionsPath+"/"+id+"/ssh-ready" {
			t.Errorf("unexpected heartbeat: %s %s", r.Method, r.URL.Path)
		}
		switch requests.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusConflict)
		}
	}))
	defer controller.Close()
	t.Setenv("KNOCK_API_URL", controller.URL)
	t.Setenv("KNOCK_API_URL_FILE", "")
	t.Setenv("KNOCK_DEVICE_TOKEN", "fixture")
	t.Setenv("KNOCK_DEVICE_TOKEN_FILE", "")
	t.Setenv("KNOCK_API_CA_FILE", "")

	pulse := func() error {
		return pulseKnockSSH(t.Context(), id, "vos_support", []string{"vos_support"}, "", 28001, 28002, netip.AddrPort{}, netip.AddrPort{}, false)
	}
	heartbeat := time.Now()
	if err := pulse(); err == nil || !canRetryKnockSSH(heartbeat.Add(time.Second), heartbeat, heartbeat, err) {
		t.Fatalf("temporary failure should be retried: %v", err)
	}
	if err := pulse(); err != nil {
		t.Fatalf("retry did not recover: %v", err)
	}
	if err := pulse(); err == nil || canRetryKnockSSH(heartbeat.Add(2*time.Second), heartbeat, heartbeat, err) {
		t.Fatalf("a stopped session must not be retried: %v", err)
	}
}
