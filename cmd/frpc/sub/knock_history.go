package sub

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const historyLimit = 200

// deviceHistoryEntry stores only the fields shown in the device history.
type deviceHistoryEntry struct {
	ID              string    `json:"id"`
	PairingCode     string    `json:"pairing_code"`
	Developer       string    `json:"developer_id,omitempty"`
	State           string    `json:"state"`
	Initiator       string    `json:"initiator,omitempty"`
	DurationMinutes int       `json:"duration_minutes"`
	CreatedAt       time.Time `json:"created_at"`
}

func (a *knockApp) readHistory() ([]deviceHistoryEntry, error) {
	entries := []deviceHistoryEntry{}
	data, err := os.ReadFile(a.historyFile)
	if errors.Is(err, os.ErrNotExist) {
		return entries, nil
	}
	if err != nil || json.Unmarshal(data, &entries) != nil || entries == nil {
		return nil, errors.New("cannot read device history")
	}
	return entries, nil
}

func (a *knockApp) localHistory(w http.ResponseWriter) {
	a.historyMu.Lock()
	entries, err := a.readHistory()
	a.historyMu.Unlock()
	if err != nil {
		appError(w, http.StatusServiceUnavailable, "history_unavailable")
		return
	}
	_ = json.NewEncoder(w).Encode(entries)
}

func (a *knockApp) recordHistory(response []byte, list bool) {
	if a.historyFile == "" {
		return
	}
	var incoming []deviceHistoryEntry
	if list {
		if json.Unmarshal(response, &incoming) != nil {
			return
		}
	} else {
		var entry deviceHistoryEntry
		if json.Unmarshal(response, &entry) != nil {
			return
		}
		incoming = append(incoming, entry)
	}
	a.historyMu.Lock()
	defer a.historyMu.Unlock()
	old, err := a.readHistory()
	if err != nil {
		return
	}
	byID := make(map[string]deviceHistoryEntry, len(old)+len(incoming))
	for _, entry := range old {
		byID[entry.ID] = entry
	}
	for _, entry := range incoming {
		if !knockSessionID.MatchString(entry.ID) {
			continue
		}
		switch entry.State {
		case "ended", "denied", "expired":
			byID[entry.ID] = entry
		}
	}
	entries := make([]deviceHistoryEntry, 0, len(byID))
	for _, entry := range byID {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b deviceHistoryEntry) int {
		if result := b.CreatedAt.Compare(a.CreatedAt); result != 0 {
			return result
		}
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	if len(entries) > historyLimit {
		entries = entries[:historyLimit]
	}
	if slices.Equal(old, entries) {
		return
	}
	file, err := os.CreateTemp(filepath.Dir(a.historyFile), ".v-knock-history-*")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(entries)
	if errors.Join(writeErr, file.Sync(), file.Close()) == nil {
		_ = os.Rename(file.Name(), a.historyFile)
	}
}
