package api

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/move"
)

// fakeMover stands for the old controller's move.
type fakeMover struct {
	view    move.View
	report  move.Report
	blocked bool
	calls   []string
	err     error // what the next change answers
}

func (f *fakeMover) Copy(_ context.Context, receiver, address string) error {
	f.calls = append(f.calls, "copy "+receiver+" "+address)
	return f.err
}
func (f *fakeMover) Positions(context.Context) (map[string]string, error) {
	return map[string]string{"db_1": "0/5000000"}, nil
}

func (f *fakeMover) Check(context.Context) (move.Report, error) { return f.report, nil }
func (f *fakeMover) Start(context.Context) (string, move.View, error) {
	if f.err != nil {
		return "", move.View{}, f.err
	}
	f.view = move.View{ID: "mov_1", State: move.Waiting}
	return "SYN-MOVE-SECRET", f.view, nil
}
func (f *fakeMover) Cancel(context.Context) error {
	f.calls = append(f.calls, "cancel")
	return f.err
}
func (f *fakeMover) View() move.View { return f.view }
func (f *fakeMover) ChangesBlocked() (string, bool) {
	return "the cluster is moving to a new server", f.blocked
}
func (f *fakeMover) Authorize(token, receiver string) (move.View, error) {
	switch {
	case token != "SYN-MOVE-SECRET" || receiver == "":
		return move.View{}, move.ErrToken
	case receiver != "new":
		return move.View{}, move.ErrOtherServer
	}
	return f.view, nil
}
func (f *fakeMover) Prepare(_ context.Context, receiver, address string) error {
	f.calls = append(f.calls, "prepare "+receiver+" "+address)
	return f.err
}
func (f *fakeMover) Commit(_ context.Context, receiver string) error {
	f.calls = append(f.calls, "commit "+receiver)
	return f.err
}
func (f *fakeMover) Report(_ context.Context, receiver, step, problem string) error {
	f.calls = append(f.calls, "report "+step+" "+problem)
	return f.err
}

func moveEnv(t *testing.T, f *fakeMover) *testEnv {
	t.Helper()
	dir := t.TempDir()
	e := newEnv(t, func(o *Options) {
		o.Move = f
		o.Backups = backup.NewManager(o.Store, o.Secrets, dir, o.Bus, o.Log)
	})
	e.setupRoot(t)
	return e
}

func TestMoveRoutes(t *testing.T) {
	f := &fakeMover{report: move.Report{Problems: []string{}, Warnings: []string{"a cache starts empty"}}}
	e := moveEnv(t, f)
	resp, body := e.do(t, "GET", "/api/v1/cluster-move", nil, nil)
	checks, _ := body["checks"].(map[string]any)
	if resp.StatusCode != 200 || body["move"] != nil || checks == nil || len(checks["warnings"].([]any)) != 1 {
		t.Fatalf("no move: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "POST", "/api/v1/cluster-move", nil, nil)
	command, _ := body["command"].(string)
	if resp.StatusCode != 201 || body["token"] != "SYN-MOVE-SECRET" || !strings.Contains(command, "install.sh") ||
		!strings.Contains(command, "--move-from ") || strings.Contains(command, "SYN-MOVE") {
		t.Fatalf("start: %d %v", resp.StatusCode, body)
	}
	resp, body = e.do(t, "GET", "/api/v1/cluster-move", nil, nil)
	if m, _ := body["move"].(map[string]any); resp.StatusCode != 200 || m == nil || m["state"] != "waiting" {
		t.Fatalf("waiting: %d %v", resp.StatusCode, body)
	}
	f.err = &move.ChecksError{Problems: []string{"server w1 is not connected"}}
	resp, body = e.do(t, "POST", "/api/v1/cluster-move", nil, nil)
	if resp.StatusCode != 409 || !strings.Contains(strings.ToLower(errMessage(body)), "w1") {
		t.Errorf("checks failing: %d %v", resp.StatusCode, body)
	}
	f.err = move.ErrSwitched
	if resp, body := e.do(t, "DELETE", "/api/v1/cluster-move", nil, nil); resp.StatusCode != 409 {
		t.Errorf("cancel after the switch: %d %v", resp.StatusCode, body)
	}
	f.err = nil
	if resp, _ := e.do(t, "DELETE", "/api/v1/cluster-move", nil, nil); resp.StatusCode != 200 {
		t.Errorf("cancel: %d", resp.StatusCode)
	}

	// A reader sees it, and changes nothing.
	resp, ann := e.do(t, "POST", "/api/v1/iam/users", map[string]string{"email": "ann@example.com", "name": "Ann", "password": pw}, nil)
	if resp.StatusCode != 201 {
		t.Fatalf("create user: %d %v", resp.StatusCode, ann)
	}
	e.do(t, "POST", "/api/v1/iam/attachments", map[string]string{"principalType": "user", "principalId": ann["id"].(string), "policy": "ReadOnly"}, nil)
	a := e.as(t)
	a.do(t, "POST", "/api/v1/auth/login", map[string]string{"email": "ann@example.com", "password": pw}, nil)
	if resp, _ := a.do(t, "GET", "/api/v1/cluster-move", nil, nil); resp.StatusCode != 200 {
		t.Errorf("a reader: %d", resp.StatusCode)
	}
	for _, method := range []string{"POST", "DELETE"} {
		if resp, _ := a.do(t, method, "/api/v1/cluster-move", nil, nil); resp.StatusCode != 403 {
			t.Errorf("a reader %s: %d", method, resp.StatusCode)
		}
	}
}

func errMessage(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	m, _ := e["message"].(string)
	return m
}

func TestMoveHandover(t *testing.T) {
	f := &fakeMover{view: move.View{ID: "mov_1", State: move.Waiting}}
	e := moveEnv(t, f)
	// Without a session: the token is all.
	anon := e.as(t)
	hdr := func(token, receiver string) map[string]string {
		return map[string]string{"Authorization": "Move " + token, "X-Move-Receiver": receiver}
	}
	good := hdr("SYN-MOVE-SECRET", "new")
	for name, c := range map[string]struct {
		hdr  map[string]string
		want int
	}{
		"no token":       {nil, 401},
		"wrong token":    {hdr("SYN-MOVE-NO", "new"), 401},
		"another server": {hdr("SYN-MOVE-SECRET", "other"), 403},
	} {
		for _, call := range [][2]string{{"GET", ""}, {"GET", "/backup"}, {"POST", "/copy"}, {"POST", "/prepare"}, {"POST", "/commit"}, {"POST", "/report"}} {
			resp, _ := anon.do(t, call[0], "/api/v1/cluster-move/handover"+call[1], map[string]string{}, c.hdr)
			if resp.StatusCode != c.want {
				t.Errorf("%s, %s %s: %d", name, call[0], call[1], resp.StatusCode)
			}
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("done without a token: %v", f.calls)
	}
	resp, body := anon.do(t, "GET", "/api/v1/cluster-move/handover", nil, good)
	if m, _ := body["move"].(map[string]any); resp.StatusCode != 200 || m == nil || m["state"] != "waiting" || body["version"] == "" {
		t.Fatalf("status: %d %v", resp.StatusCode, body)
	}

	if body["positions"] != nil {
		t.Errorf("positions before copying: %v", body)
	}
	if resp, body := anon.do(t, "POST", "/api/v1/cluster-move/handover/copy", map[string]string{"address": "203.0.113.9"}, good); resp.StatusCode != 200 {
		t.Errorf("copy: %d %v", resp.StatusCode, body)
	}
	f.view.State = move.Copying
	resp, body = anon.do(t, "GET", "/api/v1/cluster-move/handover", nil, good)
	if p, _ := body["positions"].(map[string]any); resp.StatusCode != 200 || p["db_1"] != "0/5000000" {
		t.Errorf("positions while copying: %d %v", resp.StatusCode, body)
	}
	// Something busy: the new server keeps its copies and asks again.
	f.err = &move.ChecksError{Problems: []string{"a build is under way"}}
	if resp, body := anon.do(t, "POST", "/api/v1/cluster-move/handover/prepare", map[string]string{"address": "a"}, good); resp.StatusCode != 422 || !strings.Contains(errMessage(body), "build") {
		t.Errorf("checks at the switch: %d %v", resp.StatusCode, body)
	}
	f.err, f.calls, f.view.State = nil, f.calls[:1], move.Waiting

	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/cluster-move/handover/backup", nil)
	for k, v := range good {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	bundle, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("backup: %d %s", res.StatusCode, bundle)
	}
	if _, err := backup.Restore(bundle, e.recoveryKey, t.TempDir()+"/data", false); err != nil {
		t.Errorf("the recovery key does not open it: %v", err)
	}

	for _, c := range []struct {
		path string
		body any
	}{{"/prepare", map[string]string{"address": "203.0.113.9"}}, {"/commit", nil}, {"/report", map[string]string{"step": "restoring", "problem": "slow"}}} {
		if resp, body := anon.do(t, "POST", "/api/v1/cluster-move/handover"+c.path, c.body, good); resp.StatusCode != 200 {
			t.Errorf("%s: %d %v", c.path, resp.StatusCode, body)
		}
	}
	want := []string{"copy new 203.0.113.9", "prepare new 203.0.113.9", "commit new", "report restoring slow"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls %v", f.calls)
	}
	// An ended move gives out nothing.
	f.view.State = move.Cancelled
	if resp, _ := anon.do(t, "GET", "/api/v1/cluster-move/handover/backup", nil, good); resp.StatusCode != 409 {
		t.Errorf("the backup after a cancel: %d", resp.StatusCode)
	}
	if resp, body := anon.do(t, "GET", "/api/v1/cluster-move/handover", nil, good); resp.StatusCode != 200 {
		t.Errorf("the new server hears of the cancel: %d %v", resp.StatusCode, body)
	}
	f.err = move.ErrNotOpen
	if resp, _ := anon.do(t, "POST", "/api/v1/cluster-move/handover/commit", nil, good); resp.StatusCode != 409 {
		t.Errorf("commit after a cancel: %d", resp.StatusCode)
	}
	// Guessing is slowed down.
	last := 0
	for range 40 {
		resp, _ := anon.do(t, "GET", "/api/v1/cluster-move/handover", nil, hdr("SYN-MOVE-NO", "new"))
		last = resp.StatusCode
	}
	if last != 429 {
		t.Errorf("after many wrong tokens: %d", last)
	}
}

func TestChangesBlockedDuringAMove(t *testing.T) {
	f := &fakeMover{view: move.View{ID: "mov_1", State: move.Ready}}
	e := moveEnv(t, f)
	f.blocked = true
	resp, body := e.do(t, "POST", "/api/v1/projects", map[string]string{"name": "shop"}, nil)
	if resp.StatusCode != 409 || !strings.Contains(errMessage(body), "moving") {
		t.Errorf("a change: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/nodes/join", map[string]string{}, nil); resp.StatusCode != 409 {
		t.Errorf("a server joining: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "GET", "/api/v1/projects", nil, nil); resp.StatusCode != 200 {
		t.Errorf("reading: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "DELETE", "/api/v1/cluster-move", nil, nil); resp.StatusCode != 200 {
		t.Errorf("cancel: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/auth/logout", nil, nil); resp.StatusCode != 204 {
		t.Errorf("sign out: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "POST", "/api/v1/auth/login", map[string]string{"email": "root@example.com", "password": pw}, nil); resp.StatusCode != 200 {
		t.Errorf("sign in: %d %v", resp.StatusCode, body)
	}
	f.blocked = false
	if resp, body := e.do(t, "POST", "/api/v1/projects", map[string]string{"name": "shop"}, nil); resp.StatusCode != 201 {
		t.Errorf("after the move: %d %v", resp.StatusCode, body)
	}
}
