package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestRecoveryCommands(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(b)))
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"recovery":{"id":"rec_1","active":true,"phase":"databases","source":"s3://b/prod","backupAt":"2026-11-29T10:00:00Z",
			"manual":["point shop.example.org at 203.0.113.50"],"items":[{"kind":"database","id":"db_1","name":"orders","state":"failed","detail":"the archive is corrupt","attempts":2}]}}`)
	}))
	defer srv.Close()
	t.Setenv(EnvConfigDir, t.TempDir())
	t.Setenv(EnvProfile, "")
	t.Setenv(EnvEndpoint, srv.URL)
	t.Setenv(EnvKeyID, "")
	t.Setenv(EnvSecret, "")
	t.Setenv(EnvSessionToken, "")
	t.Setenv(EnvToken, "sc_test")

	out := run(t, "", "recovery")
	for _, want := range []string{"databases", "orders", "failed", "the archive is corrupt", "db_1", "shop.example.org", "s3://b/prod"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	run(t, "", "recovery", "retry", "db_1")
	run(t, "", "recovery", "retry", "db_1", "--to", "2026-11-28T10:00:00Z")
	want := []string{
		"GET /api/v1/cluster-restore",
		"POST /api/v1/cluster-restore/items/db_1/retry {}",
		`POST /api/v1/cluster-restore/items/db_1/retry {"targetTime":"2026-11-28T10:00:00Z"}`,
	}
	if !slices.Equal(calls, want) {
		t.Errorf("calls:\n%s", strings.Join(calls, "\n"))
	}
}
