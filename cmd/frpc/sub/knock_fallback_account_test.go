package sub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestKnockFallbackRecordRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fallback-account")
	record, err := loadKnockFallbackRecord(path)
	if err != nil || record.Account != "" {
		t.Fatalf("a missing record must not be an error: %v", err)
	}
	want := knockFallbackRecord{Account: "vivibit", Mode: knockFallbackModeHostAccount, UpdatedAt: time.Now().UTC()}
	if err := storeKnockFallbackRecord(path, want); err != nil {
		t.Fatalf("store the record: %v", err)
	}
	got, err := loadKnockFallbackRecord(path)
	if err != nil {
		t.Fatalf("load the record: %v", err)
	}
	if got.Account != want.Account || got.Mode != want.Mode {
		t.Fatalf("unexpected record: %+v", got)
	}
}

func TestKnockFallbackRecordRejectsInvalidValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fallback-account")
	for name, record := range map[string]knockFallbackRecord{
		"account": {Account: "root", Mode: knockFallbackModeHostAccount},
		"mode":    {Account: "vivibit", Mode: "unexpected"},
	} {
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadKnockFallbackRecord(path); err == nil {
			t.Fatalf("expected the %s record to be rejected", name)
		}
	}
}

func TestKnockFallbackRecordReportsOnlyChanges(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != sessionsPath+"/device-fallback-account" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var body struct {
			Account string `json:"account"`
			Mode    string `json:"mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests = append(requests, body.Account+"/"+body.Mode)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	t.Setenv("KNOCK_API_URL", server.URL)
	t.Setenv("KNOCK_API_URL_FILE", "")
	t.Setenv("KNOCK_DEVICE_TOKEN", "fixture")
	t.Setenv("KNOCK_DEVICE_TOKEN_FILE", "")
	t.Setenv("KNOCK_API_CA_FILE", "")

	path := filepath.Join(t.TempDir(), "fallback-account")
	resolver := &knockFallbackResolver{recordFile: path}
	ctx := context.Background()
	resolver.record(ctx, knockFallbackModeHostAccount, "vivibit")
	resolver.record(ctx, knockFallbackModeHostAccount, "vivibit")
	if len(requests) != 1 {
		t.Fatalf("an unchanged account must not be reported again: %v", requests)
	}
	resolver.record(ctx, knockFallbackModeHostAccount, "ictrek")
	if len(requests) != 2 || requests[1] != "ictrek/host_account" {
		t.Fatalf("a changed account must be reported: %v", requests)
	}
	stored, err := loadKnockFallbackRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Account != "ictrek" || stored.Mode != knockFallbackModeHostAccount {
		t.Fatalf("unexpected stored record: %+v", stored)
	}
}
