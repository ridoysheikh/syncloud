package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestValkeyBackupCommands(t *testing.T) {
	var calls []string
	var sent struct {
		Spec struct {
			CPU    float64        `json:"cpu"`
			Backup map[string]any `json:"backup"`
		} `json:"spec"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "PUT":
			body, _ := io.ReadAll(r.Body)
			sent.Spec.Backup = nil
			_ = json.Unmarshal(body, &sent)
			io.WriteString(w, `{}`)
		case r.Method == "POST":
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"name":"snap-20261201T000000Z.svk","size":2048}`)
		case strings.HasSuffix(r.URL.Path, "/snapshots"):
			io.WriteString(w, `{"items":[],"listError":"access denied"}`)
		default:
			io.WriteString(w, `{"engine":"valkey","spec":{"cpu":0.2,"backup":{"endpoint":"s3e_1","bucket":"old","everyHours":6,"keep":28}}}`)
		}
	}))
	defer srv.Close()
	t.Setenv(EnvConfigDir, t.TempDir())
	t.Setenv(EnvProfile, "")
	t.Setenv(EnvEndpoint, srv.URL)
	t.Setenv(EnvKeyID, "")
	t.Setenv(EnvSecret, "")
	t.Setenv(EnvSessionToken, "")
	t.Setenv(EnvToken, "sc_test")

	// Only the given settings change; the rest of the spec is sent back.
	run(t, "", "db", "backup", "config", "cache", "--bucket", "new", "--every", "2")
	if b := sent.Spec.Backup; sent.Spec.CPU != 0.2 || b["bucket"] != "new" || b["endpoint"] != "s3e_1" || b["everyHours"] != 2.0 || b["keep"] != 28.0 || b["off"] != false {
		t.Errorf("config: %+v", sent.Spec)
	}
	run(t, "", "db", "backup", "config", "cache", "--recovery-storage", "--keep", "4")
	if b := sent.Spec.Backup; b["bucket"] != nil || b["endpoint"] != nil || b["keep"] != 4.0 {
		t.Errorf("recovery storage: %+v", b)
	}
	run(t, "", "db", "backup", "config", "cache", "--off")
	if b := sent.Spec.Backup; b["off"] != true || b["bucket"] != "old" {
		t.Errorf("off: %+v", b)
	}
	calls = nil
	if out := run(t, "", "db", "backup", "now", "cache"); !strings.Contains(out, "snap-20261201T000000Z.svk") {
		t.Errorf("now: %s", out)
	}
	if !slices.Contains(calls, "POST /api/v1/databases/cache/snapshots") {
		t.Errorf("calls: %v", calls)
	}
}
