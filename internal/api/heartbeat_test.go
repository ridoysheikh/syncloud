package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/heartbeat"
)

// Knowing the heartbeat address is enough to fake a call: nothing the API
// answers contains it.
func TestHeartbeatURLIsNeverReturned(t *testing.T) {
	calls := 0
	ping := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer ping.Close()
	e := newEnv(t, func(o *Options) {
		o.Heartbeat = heartbeat.New(o.Store, o.Secrets, slog.New(slog.NewTextHandler(io.Discard, nil)))
	})
	e.setupRoot(t)
	do := func(method, path string, body any, want int) string {
		t.Helper()
		resp, out := e.do(t, method, path, body, nil)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %v, want %d", method, path, resp.StatusCode, out, want)
		}
		b, _ := json.Marshal(out)
		if strings.Contains(string(b), "secret-token") {
			t.Errorf("%s %s answers the address: %s", method, path, b)
		}
		return string(b)
	}
	const path = "/api/v1/settings/heartbeat"
	if got := do("GET", path, nil, 200); !strings.Contains(got, `"configured":false`) {
		t.Errorf("before: %s", got)
	}
	do("PUT", path, map[string]any{"url": "ftp://x/secret-token"}, 400)
	if got := do("PUT", path, map[string]any{"url": ping.URL + "/secret-token"}, 200); !strings.Contains(got, `"configured":true`) {
		t.Errorf("after: %s", got)
	}
	if got := do("POST", path+"/test", nil, 200); !strings.Contains(got, `"sent":true`) || calls != 1 {
		t.Errorf("test: %s, %d calls", got, calls)
	}
	do("GET", path, nil, 200)
	do("GET", "/api/v1/audit", nil, 200)
	do("DELETE", path, nil, 204)
	if got := do("POST", path+"/test", nil, 200); !strings.Contains(got, `"sent":false`) {
		t.Errorf("test without an address: %s", got)
	}
}
