package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Opting out must reach the server even for a database that has no backups
// yet: otherwise it would be switched on later by default.
func TestBackupOffOptsOutADatabaseWithoutBackups(t *testing.T) {
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPut {
			b, _ := io.ReadAll(r.Body)
			sent = string(b)
			_, _ = io.WriteString(w, `{}`)
			return
		}
		_, _ = io.WriteString(w, `{"spec":{"postgres":{}}}`)
	}))
	defer srv.Close()
	t.Setenv(EnvConfigDir, t.TempDir())
	t.Setenv(EnvProfile, "")
	t.Setenv(EnvEndpoint, srv.URL)
	t.Setenv(EnvKeyID, "")
	t.Setenv(EnvSecret, "")
	t.Setenv(EnvSessionToken, "")
	t.Setenv(EnvToken, "sc_test")

	run(t, "", "db", "backup", "config", "orders", "--off")
	if !strings.Contains(sent, `"backupOff":true`) {
		t.Fatalf("the update does not opt out: %s", sent)
	}
}
