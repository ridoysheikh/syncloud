package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/move"
	"github.com/ridoysheikh/syncloud/internal/recovery"
	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/version"
)

const moveToken = "SYN-MOVE-TESTTOKEN"

// oldOne is a controller being moved away from.
type oldOne struct {
	mu    sync.Mutex
	st    *store.Store
	m     *backup.Manager
	state string
	ends  string // what the preparation ends in
	calls []string
	rcv   string
}

func (o *oldOne) set(t *testing.T, state string) {
	t.Helper()
	o.state = state
	b, _ := json.Marshal(move.Record{ID: "mov_1", State: state, Receiver: o.rcv, TokenHash: "h", Paused: []string{"svc_1"},
		Finals: []move.Final{{Kind: move.KindDatabase, ID: "db_1", Name: "orders", LSN: "0/3000148"}, {Kind: move.KindGit, ID: move.KindGit, Dump: "d.sgd"}}})
	if err := o.st.SetSetting(context.Background(), move.SettingState, string(b)); err != nil {
		t.Error(err)
	}
}

func (o *oldOne) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if r.Header.Get("Authorization") != "Move "+moveToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		o.rcv = r.Header.Get("X-Move-Receiver")
		path := strings.TrimPrefix(r.URL.Path, "/api/v1/cluster-move/handover")
		o.calls = append(o.calls, r.Method+" "+path)
		switch path {
		case "/backup":
			if err := o.m.WriteBundle(r.Context(), w); err != nil {
				t.Error(err)
			}
			return
		case "/prepare":
			o.set(t, move.Preparing)
		case "":
			if o.state == move.Preparing {
				defer o.set(t, o.ends) // seen on the next look
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"version": version.Version,
			"move": map[string]any{"state": o.state, "step": "stopping writes to orders", "problem": "the dump failed"}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (o *oldOne) asked(call string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Contains(o.calls, call)
}

func TestRecoverMoveFrom(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	src := t.TempDir()
	box, rk, err := secrets.LoadOrCreate(src)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, filepath.Join(src, "syncloud.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.W.ExecContext(ctx, `INSERT INTO nodes (id, name, status, info, cert_serial, created_at, status_at, schedulable) VALUES ('node_1', 'ctl-0', 'ready', '{}', 'x', 0, 0, 1)`); err != nil {
		t.Fatal(err)
	}
	m := backup.NewManager(st, box, src, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := m.SetConfig(ctx, backup.Config{Endpoint: s.URL, Region: "us-east-1", Bucket: "backups", Prefix: "prod",
		AccessKeyID: "AK", SecretAccessKey: "SK", PathStyle: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RunNow(ctx); err != nil {
		t.Fatal(err)
	}
	old := &oldOne{st: st, m: m, ends: move.Ready}
	old.set(t, move.Waiting)
	srv := old.serve(t)

	oldAsk, oldPoll := ask, movePoll
	ask = func(string, bool) (string, error) { return "", errNoTerminal }
	movePoll = time.Millisecond
	defer func() { ask, movePoll = oldAsk, oldPoll }()
	t.Setenv("SYNCLOUD_MOVE_ALLOW_HTTP", "1")
	t.Setenv("SYNCLOUD_MOVE_TOKEN", "")

	root := t.TempDir()
	write := func(name, v string) string {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, []byte(v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dir, env := filepath.Join(root, "data"), filepath.Join(root, "controller.env")
	args := func(extra ...string) []string {
		return append([]string{"recover", "--data-dir", dir, "--env-file", env, "--public-ip", "203.0.113.50",
			"--move-from", srv.URL, "--move-token-file", write("token", moveToken),
			"--recovery-key-file", write("rk", rk), "--agent-data-dir", filepath.Join(root, "no-agent")}, extra...)
	}
	untouched := func(why string) {
		t.Helper()
		if old.asked("POST /prepare") {
			t.Fatalf("%s: the old controller was asked to stop writes", why)
		}
		if _, err := os.Stat(dir); err == nil {
			t.Fatalf("%s: restored", why)
		}
	}
	for _, flags := range [][]string{{"--s3-bucket", "b"}, {"--drill"}, {"--restore-file", "x"}, {"--take-over"}} {
		if err := run(args(append(flags, "--yes")...)); err == nil || !strings.Contains(err.Error(), "--move-from") {
			t.Errorf("%v: %v", flags, err)
		}
	}
	untouched("flags")
	// Nothing is stopped on the old server until this one can do its part.
	_, wrong, err := secrets.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := run(args("--yes", "--recovery-key-file", write("wrong", wrong))); err == nil || !strings.Contains(err.Error(), "recovery key") {
		t.Errorf("a wrong key: %v", err)
	}
	untouched("wrong key")
	s.Deny("AccessDenied")
	if err := run(args("--yes")); err == nil || !strings.Contains(err.Error(), "storage") {
		t.Errorf("storage that cannot be read: %v", err)
	}
	untouched("storage")
	s.Deny("")
	if err := run(args()); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Errorf("without a person or --yes: %v", err)
	}
	untouched("no confirmation")

	// The old controller cannot prepare: it carries on, nothing here.
	old.ends = move.Failed
	if err := run(args("--yes")); err == nil || !strings.Contains(err.Error(), "the dump failed") || !strings.Contains(err.Error(), "carries on") {
		t.Errorf("a failed preparation: %v", err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("restored after a failed preparation")
	}

	old.ends, old.calls = move.Ready, nil
	old.set(t, move.Waiting)
	if err := run(args("--yes")); err != nil {
		t.Fatal(err)
	}
	if !old.asked("POST /prepare") || old.asked("POST /commit") {
		t.Errorf("calls %v", old.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "controller.claim")); err == nil {
		t.Error("it claims the storage before it verified anything")
	}
	for _, p := range []string{filepath.Join(dir, "syncloud.db"), filepath.Join(dir, "local-rejoin.token"), env} {
		if _, err := os.Stat(p); err != nil {
			t.Error(err)
		}
	}
	dst, err := store.Open(ctx, filepath.Join(dir, "syncloud.db"))
	if err != nil {
		t.Fatal(err)
	}
	state, ok, err := recovery.LoadState(ctx, dst)
	if err != nil || !ok || !state.Active || !state.Drill || state.Move == nil || state.Move.From != srv.URL ||
		len(state.Move.Finals) != 2 || state.Move.Finals[0].LSN != "0/3000148" || state.NewIP != "203.0.113.50" {
		t.Fatalf("state: %+v %+v %v", state, state.Move, err)
	}
	raw, _, _ := dst.GetSetting(ctx, recovery.SettingState)
	if strings.Contains(raw, moveToken) {
		t.Error("the token is stored unsealed")
	}
	dstBox, err := secrets.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if token, err := recovery.MoveToken(dstBox, state.Move); err != nil || token != moveToken {
		t.Errorf("the controller cannot read the token: %q %v", token, err)
	}
	if _, ok, _ := dst.GetSetting(ctx, move.SettingState); ok {
		t.Error("the restored controller thinks it is the one being left")
	}
	dst.Close()
	// Run again: it carries on without asking the old controller anything.
	old.calls = nil
	if err := run(args("--yes")); err != nil {
		t.Errorf("run again: %v", err)
	}
	if len(old.calls) != 0 {
		t.Errorf("asked again: %v", old.calls)
	}
}
