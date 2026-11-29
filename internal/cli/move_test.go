package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestClusterMoveCommands(t *testing.T) {
	var calls []string
	state := `{"move":null,"checks":{"problems":["server w1 is not connected"],"warnings":["database sessions starts empty"]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" {
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"move":{"id":"mov_1","state":"waiting","expiresAt":"2026-11-29T11:00:00Z"},"token":"SYN-MOVE-ABC","command":"curl x | sudo bash -s -- --move-from https://old.example.com"}`)
			return
		}
		io.WriteString(w, state)
	}))
	defer srv.Close()
	t.Setenv(EnvConfigDir, t.TempDir())
	t.Setenv(EnvProfile, "")
	t.Setenv(EnvEndpoint, srv.URL)
	t.Setenv(EnvKeyID, "")
	t.Setenv(EnvSecret, "")
	t.Setenv(EnvSessionToken, "")
	t.Setenv(EnvToken, "sc_test")

	check := func(out string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("output lacks %q:\n%s", w, out)
			}
		}
	}
	check(run(t, "", "cluster", "move", "status"), "w1 is not connected", "starts empty")
	check(run(t, "", "cluster", "move", "start"), "SYN-MOVE-ABC", "--move-from https://old.example.com", "once")
	state = `{"move":{"id":"mov_1","state":"ready","step":"waiting for the new server","address":"203.0.113.9","newStep":"restoring orders","newProblem":"slow"},"checks":{"problems":[],"warnings":[]}}`
	check(run(t, "", "cluster", "move", "status"), "ready", "waiting for the new server", "203.0.113.9", "restoring orders", "slow")
	state = `{"move":{"id":"mov_1","state":"copying","address":"203.0.113.9","newStep":"copying orders: 12 MB behind"},"checks":{"problems":[],"warnings":[]}}`
	check(run(t, "", "cluster", "move", "status"), "copying", "Nothing has stopped", "12 MB behind")
	run(t, "", "cluster", "move", "cancel")
	want := []string{"GET /api/v1/cluster-move", "POST /api/v1/cluster-move", "GET /api/v1/cluster-move", "GET /api/v1/cluster-move", "DELETE /api/v1/cluster-move"}
	if !slices.Equal(calls, want) {
		t.Errorf("calls:\n%s", strings.Join(calls, "\n"))
	}
}
