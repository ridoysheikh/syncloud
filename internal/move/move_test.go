package move

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// cluster fakes everything a move works through and records what is asked.
type cluster struct {
	mu    sync.Mutex
	calls []string
	dbs   []Database
	svcs  []Service
	facts Facts
	// running tasks per service; stopped ones drop to 0 once enqueued.
	running map[string]int
	fail    string        // the call that fails
	block   chan struct{} // Freeze waits for it, or for the context
	frozen  func() bool   // whether the mover held the database at Freeze
	retired int
}

func (c *cluster) log(s string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, s)
	if c.fail == s {
		return errors.New(s + " failed")
	}
	return nil
}

func (c *cluster) did() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

func (c *cluster) MoveList(context.Context) ([]Database, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.dbs), nil
}

func (c *cluster) SwitchAway(_ context.Context, id string) error {
	if err := c.log("switch " + id); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.dbs {
		if c.dbs[i].ID == id {
			c.dbs[i].Here, c.dbs[i].CanSwitch, c.dbs[i].Primary = false, false, 1
		}
	}
	return nil
}

func (c *cluster) Freeze(ctx context.Context, id string) (Final, error) {
	if err := c.log("freeze " + id); err != nil {
		return Final{}, err
	}
	if c.block != nil {
		select {
		case <-c.block:
		case <-ctx.Done():
			return Final{}, ctx.Err()
		}
	}
	return Final{Kind: KindDatabase, ID: id, Name: id, LSN: "0/3000000"}, nil
}

func (c *cluster) Position(_ context.Context, id string) (string, error) {
	return "0/1000000", c.log("position " + id)
}

func (c *cluster) StopMembers(_ context.Context, id string) error { return c.log("stop " + id) }
func (c *cluster) Release(_ context.Context, id string) error     { return c.log("release " + id) }

func (c *cluster) Services(context.Context) ([]Service, error) { return c.svcs, nil }
func (c *cluster) Running(_ context.Context, id string) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running[id], nil
}
func (c *cluster) Enqueue(id string) {
	_ = c.log("enqueue " + id)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running[id] = 0
}

// waitFor waits until the call was made.
func (c *cluster) waitFor(t *testing.T, call string) {
	t.Helper()
	for range 2000 {
		if slices.Contains(c.did(), call) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%q was never asked: %v", call, c.did())
}

type fakeGit struct{ c *cluster }

func (g fakeGit) Enabled() bool { return true }
func (g fakeGit) Changed()      { _ = g.c.log("git changed") }
func (g fakeGit) Dump(context.Context) (string, error) {
	if err := g.c.log("dump"); err != nil {
		return "", err
	}
	return "git-20261129T000000Z.sgd", nil
}

func (c *cluster) Facts(context.Context) (Facts, error) {
	f := c.facts
	f.Databases, _ = c.MoveList(context.Background())
	return f, nil
}
func (c *cluster) Backup(context.Context) error { return c.log("backup") }
func (c *cluster) Retire(context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.retired++
}

// newCluster: orders and cache live on the controller's server, ha can switch
// to a worker, far lives on a worker. web uses orders, api uses ha.
func newCluster() *cluster {
	db := func(id string, here, can, cache bool) Database {
		return Database{ID: id, Name: id, Engine: "postgres", Health: "healthy", Here: here, CanSwitch: can, Cache: cache, BackedUp: true}
	}
	return &cluster{
		dbs: []Database{db("orders", true, false, false), db("cache", true, false, true), db("ha", true, true, false), db("far", false, false, false)},
		svcs: []Service{
			{ID: "web", Name: "web", Desired: 2, Env: []string{"orders"}},
			{ID: "idle", Name: "idle", Desired: 0, Env: []string{"orders"}},
			{ID: "api", Name: "api", Desired: 1, Env: []string{"ha"}},
		},
		running: map[string]int{"web": 2, "api": 1},
	}
}

type rig struct {
	*Mover
	c   *cluster
	st  *store.Store
	now time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &rig{c: newCluster(), st: st, now: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}
	r.Mover = r.open(t)
	return r
}

// open is a mover over the rig's store, as after a start of the controller.
func (r *rig) open(t *testing.T) *Mover {
	t.Helper()
	m, err := New(context.Background(), r.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	m.Databases, m.Apps, m.Git, m.Cluster = r.c, r.c, fakeGit{r.c}, r.c
	m.Uses = func(d Database, s Service) bool { return slices.Contains(s.Env, d.ID) }
	m.now = func() time.Time { return r.now }
	m.poll = time.Millisecond
	return m
}

// ready starts a move and runs its preparation to the end.
func (r *rig) ready(t *testing.T) (token string) {
	t.Helper()
	ctx := context.Background()
	token, _, err := r.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Prepare(ctx, "new", "203.0.113.9"); err != nil {
		t.Fatal(err)
	}
	r.Wait()
	return token
}

// clean: nothing is held, paused or frozen.
func (r *rig) clean(t *testing.T, when string) {
	t.Helper()
	if r.Held("jobs") || r.DatabaseHeld("orders") || r.ServicePaused("web") || r.GitFrozen() || r.Retired() {
		t.Errorf("%s: something is still held", when)
	}
	if _, blocked := r.ChangesBlocked(); blocked {
		t.Errorf("%s: changes are still blocked", when)
	}
}

func TestStartRefusesWithProblems(t *testing.T) {
	r := newRig(t)
	r.c.facts.Offline = []string{"w2"}
	_, _, err := r.Start(context.Background())
	var checks *ChecksError
	if !errors.As(err, &checks) || !strings.Contains(err.Error(), "w2") {
		t.Fatalf("start with a node offline: %v", err)
	}
	r.c.facts.Offline = nil
	token, v, err := r.Start(context.Background())
	if err != nil || !strings.HasPrefix(token, TokenPrefix) || v.State != Waiting {
		t.Fatalf("start: %q %+v %v", token, v, err)
	}
	if v.TokenHash != "" {
		t.Error("the view shows the token's hash")
	}
	raw, _, _ := r.st.GetSetting(context.Background(), SettingState)
	if strings.Contains(raw, token) {
		t.Error("the token is stored in plain text")
	}
	r.clean(t, "waiting")
	if _, _, err := r.Start(context.Background()); !errors.Is(err, ErrOpen) {
		t.Errorf("a second start: %v", err)
	}
}

func TestTokenExpiresAndBindsOneServer(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	token, _, err := r.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Authorize("SYN-MOVE-WRONG", "new"); !errors.Is(err, ErrToken) {
		t.Errorf("wrong token: %v", err)
	}
	if _, err := r.Authorize(token, ""); !errors.Is(err, ErrToken) {
		t.Errorf("no receiver: %v", err)
	}
	r.now = r.now.Add(time.Hour + time.Second)
	if _, err := r.Authorize(token, "new"); !errors.Is(err, ErrExpired) {
		t.Errorf("after an hour: %v", err)
	}
	if err := r.Prepare(ctx, "new", "a"); !errors.Is(err, ErrExpired) {
		t.Errorf("prepare after an hour: %v", err)
	}
	r.now = r.now.Add(-2 * time.Minute)
	if err := r.Prepare(ctx, "new", "a"); err != nil {
		t.Fatal(err)
	}
	r.Wait()
	r.now = r.now.Add(3 * time.Hour) // a bound server keeps its token
	if _, err := r.Authorize(token, "new"); err != nil {
		t.Errorf("the bound server later: %v", err)
	}
	if _, err := r.Authorize(token, "another"); !errors.Is(err, ErrOtherServer) {
		t.Errorf("another server: %v", err)
	}
	if err := r.Prepare(ctx, "another", "b"); !errors.Is(err, ErrOtherServer) {
		t.Errorf("prepare by another server: %v", err)
	}
	if err := r.Commit(ctx, "another"); !errors.Is(err, ErrOtherServer) {
		t.Errorf("commit by another server: %v", err)
	}
	if err := r.Prepare(ctx, "new", "a"); err != nil {
		t.Errorf("asking again: %v", err)
	}
}

func TestPrepareOrder(t *testing.T) {
	r := newRig(t)
	r.ready(t)
	v := r.View()
	if v.State != Ready {
		t.Fatalf("state %s: %s", v.State, v.Problem)
	}
	want := []string{"switch ha", "enqueue web", "freeze orders", "stop orders", "git changed", "dump", "backup"}
	if got := r.c.did(); !slices.Equal(got, want) {
		t.Errorf("calls\n got %v\nwant %v", got, want)
	}
	if !r.ServicePaused("web") || r.ServicePaused("api") || r.ServicePaused("idle") {
		t.Error("only what uses a database that moves is paused")
	}
	if !r.DatabaseHeld("orders") || r.DatabaseHeld("ha") || r.DatabaseHeld("far") || r.DatabaseHeld("cache") {
		t.Error("only the moved database is held")
	}
	if !r.GitFrozen() || !r.Held("jobs") || r.Held("notify") {
		t.Error("the Git server is frozen and work held, notifications not")
	}
	if _, blocked := r.ChangesBlocked(); !blocked || r.Retired() {
		t.Error("changes are blocked; the controller is not retired yet")
	}
	if len(v.Finals) != 2 || v.Finals[0].LSN != "0/3000000" || v.Finals[1].Kind != KindGit || v.Finals[1].Dump == "" {
		t.Errorf("finals %+v", v.Finals)
	}
	if v.Primaries["ha"] != 1 {
		t.Errorf("primaries %v", v.Primaries)
	}
}

func TestPrepareWaitsForServicesToStop(t *testing.T) {
	r := newRig(t)
	r.stopWait = 20 * time.Millisecond
	stuck := &stuckApps{r.c}
	r.Apps = stuck
	r.ready(t)
	if v := r.View(); v.State != Failed || !strings.Contains(v.Problem, "web") {
		t.Fatalf("state %s: %s", v.State, v.Problem)
	}
	if slices.Contains(r.c.did(), "freeze orders") {
		t.Error("the database was frozen while a service still ran")
	}
	r.clean(t, "after the failure")
}

// stuckApps never stop their tasks.
type stuckApps struct{ *cluster }

func (s *stuckApps) Enqueue(id string) { _ = s.log("enqueue " + id) }

func TestPrepareFailureResumesEverything(t *testing.T) {
	for _, step := range []string{"switch ha", "freeze orders", "stop orders", "dump", "backup"} {
		r := newRig(t)
		r.c.fail = step
		r.ready(t)
		v := r.View()
		if v.State != Failed || !strings.Contains(v.Problem, step+" failed") {
			t.Errorf("%s: state %s: %q", step, v.State, v.Problem)
		}
		r.clean(t, step)
		calls := r.c.did()
		frozen := slices.Contains(calls, "freeze orders")
		if slices.Contains(calls, "release orders") != frozen {
			t.Errorf("%s: calls %v", step, calls)
		}
		if i := slices.Index(calls, "enqueue web"); i >= 0 && !slices.Contains(calls[i+1:], "enqueue web") {
			t.Errorf("%s: the service was not started again: %v", step, calls)
		}
		if slices.Contains(calls, "dump") && calls[len(calls)-1] != "git changed" && !slices.Contains(calls[slices.Index(calls, "dump"):], "git changed") {
			t.Errorf("%s: the Git server stays frozen: %v", step, calls)
		}
	}
}

func TestPrepareRefusesWithProblems(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, _, err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	r.c.facts.Busy = []string{"a deployment of web"}
	if err := r.Prepare(ctx, "new", "a"); err != nil {
		t.Fatal(err)
	}
	r.Wait()
	if v := r.View(); v.State != Failed || !strings.Contains(v.Problem, "deployment") || len(r.c.did()) != 0 {
		t.Errorf("state %s %q, calls %v", v.State, v.Problem, r.c.did())
	}
}

func TestCancel(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	if err := r.Cancel(ctx); !errors.Is(err, ErrNoMove) {
		t.Errorf("nothing to cancel: %v", err)
	}
	token, _, _ := r.Start(ctx)
	if err := r.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	if v, err := r.Authorize(token, "new"); err != nil || v.State != Cancelled {
		t.Errorf("the new server hears of the cancel: %+v %v", v, err)
	}
	if err := r.Prepare(ctx, "new", "a"); !errors.Is(err, ErrNotOpen) {
		t.Errorf("prepare after a cancel: %v", err)
	}

	// While the preparation runs.
	r = newRig(t)
	r.c.block = make(chan struct{})
	if _, _, err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Prepare(ctx, "new", "a"); err != nil {
		t.Fatal(err)
	}
	r.c.waitFor(t, "freeze orders")
	if err := r.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	if v := r.View(); v.State != Cancelled {
		t.Errorf("state %s", v.State)
	}
	r.clean(t, "cancelled while preparing")
	if !slices.Contains(r.c.did(), "release orders") || slices.Contains(r.c.did(), "backup") {
		t.Errorf("calls %v", r.c.did())
	}

	// When ready.
	r = newRig(t)
	r.ready(t)
	if err := r.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	r.clean(t, "cancelled when ready")
	if err := r.Commit(ctx, "new"); !errors.Is(err, ErrNotOpen) {
		t.Errorf("commit after a cancel: %v", err)
	}
	if _, _, err := r.Start(ctx); err != nil {
		t.Errorf("a new move after a cancel: %v", err)
	}
}

func TestCommit(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.ready(t)
	if err := r.Commit(ctx, "new"); err != nil {
		t.Fatal(err)
	}
	if !r.Retired() || !r.Held("jobs") || !r.DatabaseHeld("orders") || !r.ServicePaused("web") || !r.GitFrozen() {
		t.Error("a retired controller keeps its holds")
	}
	if err := r.Commit(ctx, "new"); err != nil {
		t.Errorf("committing again: %v", err)
	}
	r.Wait()
	if r.c.retired != 1 {
		t.Errorf("retired %d times", r.c.retired)
	}
	if err := r.Cancel(ctx); !errors.Is(err, ErrSwitched) {
		t.Errorf("cancel after the commit: %v", err)
	}
	if m := r.open(t); !m.Retired() {
		t.Error("a restart forgot the commit")
	}
}

func TestCommitAndCancelRace(t *testing.T) {
	ctx := context.Background()
	for range 5 {
		r := newRig(t)
		r.ready(t)
		var commit, cancel error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); commit = r.Commit(ctx, "new") }()
		go func() { defer wg.Done(); cancel = r.Cancel(ctx) }()
		wg.Wait()
		r.Wait()
		if (commit == nil) == (cancel == nil) {
			t.Fatalf("commit %v, cancel %v: exactly one wins", commit, cancel)
		}
		if r.Retired() != (commit == nil) {
			t.Fatalf("retired %v with commit %v", r.Retired(), commit)
		}
	}
}

func TestCommitRefusedAfterFailover(t *testing.T) {
	r := newRig(t)
	r.ready(t)
	r.c.mu.Lock()
	r.c.dbs[3].Primary = 2 // far failed over
	r.c.mu.Unlock()
	err := r.Commit(context.Background(), "new")
	if !errors.Is(err, ErrFailedOver) || !strings.Contains(err.Error(), "far") || r.Retired() {
		t.Errorf("commit: %v, retired %v", err, r.Retired())
	}
}

func TestRestartWhilePreparingFails(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.c.block = make(chan struct{})
	if _, _, err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Prepare(ctx, "new", "a"); err != nil {
		t.Fatal(err)
	}
	r.c.waitFor(t, "freeze orders")
	m := r.open(t) // the controller starts again
	m.Resume(ctx)
	if v := m.View(); v.State != Failed || !strings.Contains(v.Problem, "restarted") {
		t.Errorf("state %s %q", v.State, v.Problem)
	}
	if m.DatabaseHeld("orders") || m.ServicePaused("web") {
		t.Error("still held")
	}
	if calls := r.c.did(); !slices.Contains(calls, "release orders") {
		t.Errorf("calls %v", calls)
	}
	close(r.c.block)
	r.Wait()
}

func TestRestartKeepsReadyHolds(t *testing.T) {
	r := newRig(t)
	r.ready(t)
	m := r.open(t)
	m.Resume(context.Background())
	if m.View().State != Ready || !m.DatabaseHeld("orders") || !m.ServicePaused("web") || !m.GitFrozen() {
		t.Errorf("after a restart: %+v", m.View())
	}
}

func TestReport(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.ready(t)
	if err := r.Report(ctx, "new", "restoring orders", "disk full"); err != nil {
		t.Fatal(err)
	}
	if v := r.View(); v.NewStep != "restoring orders" || v.NewProblem != "disk full" {
		t.Errorf("view %+v", v)
	}
}

// While the new server copies the databases, nothing here stops.
func TestCopyingStopsNothing(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	token, _, err := r.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Copy(ctx, "new", "203.0.113.9"); err != nil {
		t.Fatal(err)
	}
	if v := r.View(); v.State != Copying || v.Address != "203.0.113.9" || !v.Open() {
		t.Fatalf("copying: %+v", v)
	}
	r.clean(t, "copying")
	if calls := r.c.did(); len(calls) != 0 {
		t.Errorf("something was done here: %v", calls)
	}
	if err := r.Copy(ctx, "new", "203.0.113.9"); err != nil {
		t.Errorf("asking again: %v", err)
	}
	if err := r.Copy(ctx, "other", "x"); !errors.Is(err, ErrOtherServer) {
		t.Errorf("another server: %v", err)
	}
	if _, _, err := r.Start(ctx); !errors.Is(err, ErrOpen) {
		t.Errorf("a second move: %v", err)
	}
	r.now = r.now.Add(2 * time.Hour) // a large database takes its time
	if _, err := r.Authorize(token, "new"); err != nil {
		t.Errorf("the token later: %v", err)
	}
	if err := r.Report(ctx, "new", "copying orders", ""); err != nil || r.View().NewStep != "copying orders" {
		t.Errorf("report: %v %+v", err, r.View())
	}
	m := r.open(t)
	m.Resume(ctx)
	if m.View().State != Copying {
		t.Errorf("after a restart: %+v", m.View())
	}
	if err := m.Cancel(ctx); err != nil || m.View().State != Cancelled {
		t.Fatalf("cancel: %v %+v", err, m.View())
	}
	if err := m.Copy(ctx, "new", "x"); !errors.Is(err, ErrNotOpen) {
		t.Errorf("copy after a cancel: %v", err)
	}
	if _, _, err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(2 * time.Hour)
	if err := m.Copy(ctx, "new", "x"); !errors.Is(err, ErrExpired) {
		t.Errorf("an expired token: %v", err)
	}
}

// After copying for hours, something busy at that moment must not end the
// move: the new server asks again.
func TestPrepareFromCopying(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	if _, _, err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Copy(ctx, "new", "a"); err != nil {
		t.Fatal(err)
	}
	r.c.facts.Busy = []string{"a deployment of web"}
	var checks *ChecksError
	if err := r.Prepare(ctx, "new", "a"); !errors.As(err, &checks) || !strings.Contains(err.Error(), "deployment") {
		t.Fatalf("busy: %v", err)
	}
	if v := r.View(); v.State != Copying || len(r.c.did()) != 0 {
		t.Fatalf("after the refusal: %+v %v", v, r.c.did())
	}
	r.c.facts.Busy = nil
	if err := r.Prepare(ctx, "new", "a"); err != nil {
		t.Fatal(err)
	}
	r.Wait()
	if v := r.View(); v.State != Ready {
		t.Errorf("state %s: %s", v.State, v.Problem)
	}
}

// Only what will move by way of the storage can be copied ahead.
func TestPositions(t *testing.T) {
	r := newRig(t)
	r.c.dbs = append(r.c.dbs,
		Database{ID: "kv", Name: "kv", Engine: "valkey", Here: true, BackedUp: true},
		Database{ID: "scratch", Name: "scratch", Engine: "postgres", Here: true})
	got, err := r.Positions(context.Background())
	if err != nil || len(got) != 1 || got["orders"] != "0/1000000" {
		t.Errorf("%v %v", got, err)
	}
}
