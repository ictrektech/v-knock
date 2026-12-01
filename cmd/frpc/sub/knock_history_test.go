package sub

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalHistorySurvivesRestartAndOmitsConnectionData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.json")
	app := &knockApp{historyFile: path}
	app.recordHistory([]byte(`[
	  {"id":"11111111111111111111111111111111","state":"ended","pairing_code":"002341","duration_minutes":15,"created_at":"2026-12-01T00:00:00Z","ssh_public_key":"private-to-test","web_url":"hidden.example.test"},
	  {"id":"22222222222222222222222222222222","state":"ready","pairing_code":"823671","duration_minutes":15,"created_at":"2026-12-01T00:00:00Z"}
	]`), true)
	app.recordHistory([]byte(`[]`), true)
	restarted := &knockApp{historyFile: path}
	w := httptest.NewRecorder()
	restarted.localHistory(w)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "002341") ||
		strings.Contains(body, "823671") || strings.Contains(body, "private-to-test") || strings.Contains(body, "hidden.example.test") {
		t.Fatal("local archive lost terminal history or retained connection information")
	}
}
