package sub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// The account the host accepts is a property of the device, not of a session.
// The device keeps the last confirmed account so a restarted application still
// knows which account to offer, and reports it to the control server so the
// operator console can name the account before a session is established.
const (
	knockFallbackAccountFileEnv     = "KNOCK_FALLBACK_ACCOUNT_FILE"
	knockFallbackAccountDefaultFile = "/state/fallback-account"
	knockFallbackModeHostAccount    = "host_account"
	knockFallbackModeHostAgent      = "host_agent"
)

type knockFallbackRecord struct {
	Account   string    `json:"account"`
	Mode      string    `json:"mode"`
	UpdatedAt time.Time `json:"updated_at"`
}

// knockFallbackAccountFile returns the file that keeps the confirmed account.
// An empty result disables the record.
func knockFallbackAccountFile() string {
	if path, ok := os.LookupEnv(knockFallbackAccountFileEnv); ok {
		return path
	}
	return knockFallbackAccountDefaultFile
}

func loadKnockFallbackRecord(path string) (knockFallbackRecord, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return knockFallbackRecord{}, nil
	}
	if err != nil {
		return knockFallbackRecord{}, fmt.Errorf("cannot read the Knock host account record: %w", err)
	}
	var record knockFallbackRecord
	if json.Unmarshal(raw, &record) != nil {
		return knockFallbackRecord{}, errors.New("invalid Knock host account record")
	}
	switch record.Mode {
	case "", knockFallbackModeHostAccount, knockFallbackModeHostAgent:
	default:
		return knockFallbackRecord{}, errors.New("invalid Knock host account mode")
	}
	if record.Account != "" && (record.Account == "root" || !knockSSHUser.MatchString(record.Account)) {
		return knockFallbackRecord{}, errors.New("invalid Knock host account name")
	}
	return record, nil
}

// store writes the record beside its replacement and renames it, so a reader
// never sees a half-written account.
func storeKnockFallbackRecord(path string, record knockFallbackRecord) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	temporary := path + ".next"
	if err := os.WriteFile(temporary, raw, 0600); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

// record keeps the confirmed account on the device and reports it to the
// control server. Both sides change together: the record is replaced only
// when the account or the access mode differs from the stored one.
func (r *knockFallbackResolver) record(ctx context.Context, mode, account string) {
	if mode == "" || account == "" {
		return
	}
	if account == "root" || !knockSSHUser.MatchString(account) {
		slog.Info("Knock host account was not recorded", "reason", "invalid account name")
		return
	}
	r.recordMu.Lock()
	defer r.recordMu.Unlock()
	if r.recorded.Account == account && r.recorded.Mode == mode {
		return
	}
	r.recorded = knockFallbackRecord{Account: account, Mode: mode, UpdatedAt: time.Now().UTC()}
	if r.recordFile != "" {
		if err := storeKnockFallbackRecord(r.recordFile, r.recorded); err != nil {
			slog.Info("Knock host account record was not stored", "reason", err.Error())
		}
	}
	body, err := json.Marshal(map[string]string{"account": account, "mode": mode})
	if err != nil {
		return
	}
	if err := knockRequest(ctx, "PUT", sessionsPath+"/device-fallback-account", bytes.NewReader(body), io.Discard); err != nil {
		slog.Info("Knock host account report failed", "reason", err.Error())
		return
	}
	slog.Info("Knock host account recorded", "mode", mode, "account", account)
}

// recordAsync reports a change without holding up the caller. The report
// happens once per change, so it rarely runs.
func (r *knockFallbackResolver) recordAsync(mode, account string) {
	r.recordMu.Lock()
	unchanged := r.recorded.Account == account && r.recorded.Mode == mode
	r.recordMu.Unlock()
	if unchanged {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		r.record(ctx, mode, account)
	}()
}

// restore loads the recorded account so the application knows the account
// before it probes the host again.
func (r *knockFallbackResolver) restore() {
	if r.recordFile == "" {
		return
	}
	record, err := loadKnockFallbackRecord(r.recordFile)
	if err != nil {
		slog.Info("Knock host account record was not read", "reason", err.Error())
		return
	}
	r.recordMu.Lock()
	r.recorded = record
	r.recordMu.Unlock()
	if record.Mode == knockFallbackModeHostAccount && record.Account != "" {
		r.mu.Lock()
		r.account = record.Account
		r.mu.Unlock()
	}
}

// knockFallbackAccountPath keeps the record beside the other device state.
func knockFallbackAccountPath() string {
	path := knockFallbackAccountFile()
	if path == "" || !filepath.IsAbs(path) {
		return ""
	}
	return path
}
