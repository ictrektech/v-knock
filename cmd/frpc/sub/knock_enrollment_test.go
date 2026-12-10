package sub

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKnockEnrollmentReusesCredentialAfterRetry(t *testing.T) {
	const uuid = "ea16d772-b872-4ffa-8190-697311041f3e"
	issuer := strings.Repeat("a", 64)
	var requests [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != sessionsPath+"/device-enrollment" ||
			r.Header.Get("Authorization") != "Bearer "+issuer {
			t.Error("unexpected enrollment request")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		requests = append(requests, raw)
		if len(requests) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	t.Setenv("KNOCK_API_URL", server.URL)
	t.Setenv("KNOCK_API_URL_FILE", "")
	path := filepath.Join(t.TempDir(), "device-token")
	var status knockStatusError
	if err := enrollKnockDevice(t.Context(), uuid, path, issuer); !errors.As(err, &status) || status != http.StatusServiceUnavailable {
		t.Fatalf("expected retriable server failure, got %v", err)
	}
	if err := enrollKnockDevice(t.Context(), uuid, path, issuer); err != nil {
		t.Fatal(err)
	}
	token, err := readKnockCredential(path)
	if err != nil || token == issuer || len(requests) != 2 ||
		!bytes.Equal(requests[0], requests[1]) || !bytes.Contains(requests[1], []byte(token)) {
		t.Fatal("enrollment did not reuse the locally persisted device credential")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureKnockCredential(path); err == nil {
		t.Fatal("accepted a world-readable credential")
	}
}

func TestKnockSelfEnrollmentUsesOnlyLocalCredential(t *testing.T) {
	const device = "ea16d772-b872-4ffa-8190-697311041f3e"
	seen := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != sessionsPath+"/device-self-enrollment" || r.ContentLength != 0 {
			t.Error("unexpected self-enrollment request")
		}
		seen <- strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		_, _ = io.WriteString(w, `{"uuid":"`+device+`"}`)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "device-token")
	t.Setenv("KNOCK_API_URL", server.URL)
	t.Setenv("KNOCK_API_URL_FILE", "")
	t.Setenv("KNOCK_ENROLLMENT_CREDENTIAL_PATH", path)
	for range 2 {
		cmd := knockSelfEnrollDeviceCommand()
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), device) {
			t.Fatal("missing registered device UUID")
		}
	}
	token, err := readKnockCredential(path)
	if err != nil || !isKnockEnrollmentCredential(token) || <-seen != token || <-seen != token {
		t.Fatal("automatic enrollment did not use the persistent local credential")
	}
}
