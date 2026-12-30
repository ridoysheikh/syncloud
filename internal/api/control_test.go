package api

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/replica"
	"github.com/ridoysheikh/syncloud/internal/store"
)

type fakeControl struct {
	progress map[string]replica.Progress
	changed  int
	handed   string
	copiedTo string
	since    time.Time
}

func (f *fakeControl) History() (string, time.Time) { return f.copiedTo, f.since }

func (f *fakeControl) Progress() map[string]replica.Progress { return f.progress }
func (f *fakeControl) Changed()                              { f.changed++ }
func (f *fakeControl) HandOver(_ context.Context, node string) error {
	f.handed = node
	return nil
}

func TestControllers(t *testing.T) {
	ctx := context.Background()
	control := &fakeControl{}
	var st *store.Store
	var reg *nodes.Registry
	e := newEnv(t, func(o *Options) {
		st = o.Store
		reg = nodes.NewRegistry(o.Store, events.NewBus(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		o.Nodes, o.Control = reg, control
	})
	e.setupRoot(t)
	for i, name := range []string{"ctl-0", "w-01", "w-02", "off", "w-03", "w-04"} {
		now := time.Now()
		n := store.Node{ID: "node_" + name, Name: name, CertSerial: name, CreatedAt: now}
		if err := st.CreateJoinToken(ctx, store.JoinToken{ID: "tok_" + name, TokenHash: name, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if err := st.JoinNode(ctx, name, n, now); err != nil {
			t.Fatal(err)
		}
		reg.Added(n)
		if name == "off" {
			continue
		}
		reg.Connected(ctx, n.ID, nodes.Info{Hostname: name})
		pool := func(kind string) store.IndexPool { return store.IndexPool{Kind: kind, Min: i + 1, Max: 254} }
		if _, err := st.AllocateNodeNetwork(ctx, n.ID, pool("mesh"), pool("subnet"), time.Hour, now); err != nil {
			t.Fatal(err)
		}
	}
	do := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		resp, out := e.do(t, method, path, body, nil)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %v, want %d", method, path, resp.StatusCode, out, want)
		}
		return out
	}
	roles := func(out map[string]any) string {
		var s []string
		for _, c := range out["controllers"].([]any) {
			m := c.(map[string]any)
			s = append(s, m["node"].(string)+"="+m["role"].(string))
		}
		return strings.Join(s, " ")
	}
	missing := func(out map[string]any) string {
		var s []string
		for _, m := range out["missing"].([]any) {
			s = append(s, m.(string))
		}
		return strings.Join(s, "; ")
	}

	one := do("GET", "/api/v1/controllers", nil, 200)
	if roles(one) != "ctl-0=leader" || one["automatic"] != false || !strings.Contains(missing(one), "standby") {
		t.Fatalf("a single controller: %v", one)
	}
	do("POST", "/api/v1/controllers", map[string]any{"node": "nope"}, 404)
	do("POST", "/api/v1/controllers", map[string]any{"node": "ctl-0"}, 409)
	do("POST", "/api/v1/controllers", map[string]any{"node": "off"}, 409)
	do("POST", "/api/v1/controllers", map[string]any{"node": "w-01", "role": "boss"}, 400)
	if control.changed != 0 {
		t.Fatal("a refused change restarted the controller")
	}

	added := do("POST", "/api/v1/controllers", map[string]any{"node": "w-01"}, 201)
	warnings := ""
	for _, w := range added["warnings"].([]any) {
		warnings += w.(string)
	}
	if !strings.Contains(warnings, "every secret") {
		t.Errorf("no warning about the secrets: %q", warnings)
	}
	if cmd := added["command"].(string); !strings.Contains(cmd, "install.sh") || !strings.Contains(cmd, "--standby") {
		t.Errorf("command: %q", cmd)
	}
	if control.changed != 1 {
		t.Errorf("changed %d times", control.changed)
	}
	// Two voters that are not running would leave this one without a majority.
	do("POST", "/api/v1/controllers", map[string]any{"node": "w-02"}, 409)
	witness := do("POST", "/api/v1/controllers", map[string]any{"node": "w-02", "role": "witness"}, 201)
	if witness["command"] != "" {
		t.Errorf("a witness needs no command: %v", witness)
	}
	waiting := do("GET", "/api/v1/controllers", nil, 200)
	if roles(waiting) != "ctl-0=leader w-01=standby w-02=witness" || waiting["automatic"] != false || !strings.Contains(missing(waiting), "w-01") {
		t.Fatalf("before the standby runs: %v", waiting)
	}
	do("POST", "/api/v1/controllers/w-01/hand-over", nil, 409) // it has no copy yet

	control.progress = map[string]replica.Progress{"w-01": {Copy: true, Behind: 120}}
	ready := do("GET", "/api/v1/controllers", nil, 200)
	if ready["automatic"] != true || missing(ready) != "" {
		t.Fatalf("with a standby and a witness: %v", ready)
	}
	if w := ready["controllers"].([]any)[1].(map[string]any); w["copy"] != true || w["behindBytes"] != float64(120) || w["connected"] != true {
		t.Errorf("standby progress: %v", w)
	}
	// The standby the metrics and logs are copied to says since when.
	control.copiedTo, control.since = "w-01", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	listed := do("GET", "/api/v1/controllers", nil, 200)["controllers"].([]any)
	if got := listed[1].(map[string]any)["historySince"]; got != "2026-12-01T10:00:00Z" {
		t.Errorf("history since: %v", got)
	}
	if _, ok := listed[2].(map[string]any)["historySince"]; ok {
		t.Error("a witness holds no history")
	}
	do("POST", "/api/v1/controllers/w-02/hand-over", nil, 409)
	do("POST", "/api/v1/controllers/w-01/hand-over", nil, 202)
	if control.handed != "w-01" {
		t.Errorf("handed over to %q", control.handed)
	}

	// Five voters with two down: losing a running one too would leave the
	// leader alone against them, so a down one goes first.
	control.progress = map[string]replica.Progress{"w-01": {Copy: true}}
	do("POST", "/api/v1/controllers", map[string]any{"node": "w-03", "role": "witness"}, 201)
	do("POST", "/api/v1/controllers", map[string]any{"node": "w-04", "role": "witness"}, 201)
	reg.Disconnected(ctx, "node_w-03")
	reg.Disconnected(ctx, "node_w-04")
	refused := do("DELETE", "/api/v1/controllers/w-02", nil, 409)
	if msg, _ := refused["error"].(map[string]any); msg == nil || !strings.Contains(msg["message"].(string), "w-03 and w-04") {
		t.Errorf("why it is refused: %v", refused)
	}
	do("DELETE", "/api/v1/controllers/w-03", nil, 204)
	do("DELETE", "/api/v1/controllers/w-04", nil, 204)

	// A controller is removed from that list before its server is.
	do("DELETE", "/api/v1/nodes/node_w-01", nil, 409)
	do("DELETE", "/api/v1/controllers/ctl-0", nil, 409)
	do("DELETE", "/api/v1/controllers/off", nil, 404)
	do("DELETE", "/api/v1/controllers/w-02", nil, 204)
	do("DELETE", "/api/v1/controllers/w-01", nil, 204)
	if got := roles(do("GET", "/api/v1/controllers", nil, 200)); got != "ctl-0=leader" {
		t.Errorf("after removing all: %s", got)
	}
}
