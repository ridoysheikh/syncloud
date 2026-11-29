package recovery

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/dbs"
)

type fakeDB struct {
	healthy, backedUp bool
	err               error
}

type fakeWorld struct {
	log []string

	claimErr, readyErr error

	list    []dbs.RecoveryDatabase
	plan    map[string]dbs.Plan
	dbState map[string]*fakeDB
	report  dbs.NodeReport

	services []Service
	serving  map[string]bool
	missing  map[string]bool // service -> its image is missing
	builds   map[string]bool // service -> built from Git

	startErr map[string]error
	kept     []string
	dnsErr   error

	gitOn, gitReady bool
	gitErr          error

	reachedErr, adoptErr error
}

func (w *fakeWorld) AdoptCopy(_ context.Context, id string, _ time.Time, lsn string) error {
	w.note("adopt %s %s", id, lsn)
	return w.adoptErr
}

func (w *fakeWorld) Reached(_ context.Context, id string, p dbs.Position) error {
	w.note("reached %s %s%s", id, p.LSN, p.Snapshot)
	return w.reachedErr
}

func (w *fakeWorld) note(format string, a ...any) { w.log = append(w.log, fmt.Sprintf(format, a...)) }

func (w *fakeWorld) count(prefix string) (n int) {
	for _, l := range w.log {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

func (w *fakeWorld) Claim(context.Context) error   { w.note("claim"); return w.claimErr }
func (w *fakeWorld) Publish(context.Context) error { w.note("publish"); return nil }
func (w *fakeWorld) Ready(context.Context) error   { return w.readyErr }

func (w *fakeWorld) RecoveryList(context.Context) ([]dbs.RecoveryDatabase, error) { return w.list, nil }
func (w *fakeWorld) PlanRecovery(_ context.Context, id string, n dbs.NodeReport) (dbs.Plan, error) {
	if p := w.plan[id]; p.Action == dbs.ActionWait && n.Gone["node_2"] {
		return dbs.Plan{Action: dbs.ActionRestore}, nil
	}
	return w.plan[id], nil
}
func (w *fakeWorld) UseSurvivor(_ context.Context, id string, o int) error {
	w.note("survivor %s %d", id, o)
	return nil
}
func (w *fakeWorld) StartRebuild(_ context.Context, id string, _ time.Time, to *time.Time) error {
	if err := w.startErr[id]; err != nil {
		return err
	}
	if to != nil {
		w.note("rebuild %s to %s", id, to.Format(time.RFC3339))
	} else {
		w.note("rebuild %s", id)
	}
	return nil
}
func (w *fakeWorld) RebuildValkey(_ context.Context, id string, _ time.Time) error {
	w.note("valkey %s", id)
	return nil
}
func (w *fakeWorld) Rebuilt(_ context.Context, id string, _ time.Time) (bool, bool, *time.Time, error) {
	d := w.dbState[id]
	return d.healthy, d.backedUp, nil, d.err
}
func (w *fakeWorld) BackupNow(_ context.Context, id string) error {
	w.note("backup %s", id)
	return nil
}
func (w *fakeWorld) ResetLostEtcd(_ context.Context, n dbs.NodeReport, _ time.Time) (bool, error) {
	w.note("etcd gone=%d", len(n.Gone))
	return false, nil
}

func (w *fakeWorld) Services(context.Context) ([]Service, error) { return w.services, nil }
func (w *fakeWorld) Serving(_ context.Context, id string) bool   { return w.serving[id] }
func (w *fakeWorld) Enqueue(id string)                           { w.note("enqueue %s", id) }

func (w *fakeWorld) Present(_ context.Context, id string) (bool, error) { return !w.missing[id], nil }
func (w *fakeWorld) Rebuild(_ context.Context, id string) (bool, error) {
	if !w.builds[id] {
		return false, nil
	}
	w.note("build %s", id)
	return true, nil
}

func (w *fakeWorld) Enabled() bool { return w.gitOn }
func (w *fakeWorld) Answers() bool { return w.gitReady }
func (w *fakeWorld) RestoreDump(_ context.Context, name string) error {
	w.note("git restore %s", name)
	return w.gitErr
}
func (w *fakeWorld) Dump(context.Context) error { w.note("git dump"); return nil }

func (w *fakeWorld) Repoint(_ context.Context, from, to string) ([]string, []string, error) {
	if w.dnsErr != nil {
		w.note("dns failed")
		return nil, nil, w.dnsErr
	}
	w.note("dns %s %s", from, to)
	return []string{"app.example.com"}, []string{"point shop.example.org at " + to}, nil
}

type rig struct {
	w     *fakeWorld
	r     *Runner
	g     *Gate
	now   time.Time
	ended int
}

func newRig(t *testing.T, drill bool) *rig {
	t.Helper()
	ctx := context.Background()
	st := gateStore(t)
	x := &rig{now: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	if err := SaveState(ctx, st, State{ID: "rec_1", Active: true, Drill: drill, StartedAt: x.now, Phase: PhaseClaim,
		OldIP: "198.51.100.1", NewIP: "203.0.113.50"}); err != nil {
		t.Fatal(err)
	}
	g, err := NewGate(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	x.g = g
	x.w = &fakeWorld{
		list: []dbs.RecoveryDatabase{
			{ID: "db_pg", Name: "orders", Engine: dbs.EnginePostgres, EnvironmentID: "env_shop", Hosts: []string{"orders.production.shop.syncloud.internal"}, BackedUp: true},
			{ID: "db_kv", Name: "cache", Engine: dbs.EngineValkey, EnvironmentID: "env_blog", Hosts: []string{"cache.production.blog.syncloud.internal"}, BackedUp: true},
		},
		plan:    map[string]dbs.Plan{"db_pg": {Action: dbs.ActionRestore}, "db_kv": {Action: dbs.ActionRestore}},
		dbState: map[string]*fakeDB{"db_pg": {}, "db_kv": {}},
		services: []Service{
			{ID: "svc_api", Name: "api", EnvironmentID: "env_shop", Desired: 2},
			{ID: "svc_blog", Name: "blog", EnvironmentID: "env_blog", Desired: 1},
			// Uses the shop database from another environment.
			{ID: "svc_report", Name: "report", EnvironmentID: "env_other", Desired: 1, Env: []string{"postgres://x@orders.production.shop.syncloud.internal:5432/orders"}},
			{ID: "svc_off", Name: "off", EnvironmentID: "env_other", Desired: 0},
		},
		serving: map[string]bool{}, missing: map[string]bool{}, builds: map[string]bool{},
		gitOn: true, gitReady: true,
	}
	x.start()
	return x
}

// start is the controller starting (again).
func (x *rig) start() {
	x.r = &Runner{Gate: x.g, Platform: x.w, Databases: x.w, Apps: x.w, Images: x.w, Git: x.w, DNS: x.w,
		Nodes:    func(context.Context) dbs.NodeReport { return x.w.report },
		Finished: func(context.Context) { x.ended++ }, NodeWait: 10 * time.Minute,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), now: func() time.Time { return x.now }, spawn: func(f func()) { f() }}
}

func (x *rig) tick(n int) {
	for range n {
		x.r.Tick(context.Background())
		x.now = x.now.Add(5 * time.Second)
	}
}

func (x *rig) item(kind, id string) Item {
	for _, it := range x.g.State().Items {
		if it.Kind == kind && it.ID == id {
			return it
		}
	}
	return Item{}
}

func TestRecoveryRunsInOrder(t *testing.T) {
	x := newRig(t, false)
	x.w.claimErr = errors.New("the storage is unreachable")
	x.tick(3)
	if s := x.g.State(); s.Phase != PhaseClaim || len(s.Items) != 0 || x.w.count("publish") != 0 || !strings.Contains(s.Problem, "unreachable") {
		t.Fatalf("before the claim: %+v %v", s, x.w.log)
	}
	x.w.claimErr, x.w.readyErr = nil, errors.New("waiting for etcd")
	x.tick(2)
	if s := x.g.State(); s.Phase != PhasePlatform || len(s.Items) != 0 || x.w.count("publish") != 1 || s.AddressedAt.IsZero() {
		t.Fatalf("waiting for the platform: %+v %v", s, x.w.log)
	}
	x.w.readyErr = nil
	x.tick(2)
	if x.w.count("rebuild db_pg") != 1 || x.w.count("valkey db_kv") != 1 || x.w.count("git restore") != 1 || x.w.count("dns 198.51.100.1 203.0.113.50") != 1 {
		t.Fatalf("started: %v", x.w.log)
	}
	if it := x.item(KindDatabase, "db_pg"); it.State != ItemRecovering {
		t.Errorf("orders: %+v", it)
	}
	if _, held := x.g.ServiceHeld(context.Background(), "svc_api"); !held {
		t.Error("api started before its database")
	}
	if it := x.item(KindService, "svc_api"); !strings.Contains(it.Detail, "orders") {
		t.Errorf("api: %+v", it)
	}
	if it := x.item(KindService, "svc_off"); it.State != ItemDone {
		t.Errorf("a stopped service: %+v", it)
	}

	// orders is up: backed up before it counts, its users start.
	x.w.dbState["db_pg"].healthy = true
	x.tick(2)
	if it := x.item(KindDatabase, "db_pg"); it.State != ItemVerifying || x.w.count("backup db_pg") < 1 {
		t.Errorf("orders: %+v %v", it, x.w.log)
	}
	for _, s := range []string{"svc_api", "svc_report"} {
		if _, held := x.g.ServiceHeld(context.Background(), s); held || x.w.count("enqueue "+s) < 1 {
			t.Errorf("%s did not start", s)
		}
	}
	if _, held := x.g.ServiceHeld(context.Background(), "svc_blog"); !held {
		t.Error("blog started before its database")
	}
	// cache keeps failing: the rest goes on.
	x.w.dbState["db_pg"].backedUp = true
	x.w.dbState["db_kv"].err = errors.New("the snapshot is damaged")
	x.w.serving["svc_api"], x.w.serving["svc_report"] = true, true
	x.tick(3)
	if it := x.item(KindDatabase, "db_pg"); it.State != ItemDone {
		t.Errorf("orders: %+v", it)
	}
	if it := x.item(KindDatabase, "db_kv"); it.State != ItemFailed || it.Attempts != 1 || !strings.Contains(it.Detail, "damaged") || it.RetryAt == nil {
		t.Errorf("cache: %+v", it)
	}
	if it := x.item(KindService, "svc_api"); it.State != ItemDone {
		t.Errorf("api: %+v", it)
	}
	if it := x.item(KindGitServer, KindGitServer); it.State != ItemDone || x.w.count("git dump") != 1 {
		t.Errorf("git: %+v %v", it, x.w.log)
	}
	if !x.g.Active() || x.ended != 0 {
		t.Fatal("finished with a failed database")
	}
	// Five tries five minutes apart, then hourly.
	for want := 2; want <= 6; want++ {
		wait := 5 * time.Minute
		if want > 5 {
			wait = time.Hour
		}
		x.now = x.now.Add(wait - time.Minute)
		x.tick(1)
		if it := x.item(KindDatabase, "db_kv"); it.Attempts != want-1 {
			t.Fatalf("retried early before try %d: %+v", want, it)
		}
		x.now = x.now.Add(2 * time.Minute)
		x.tick(3)
		if it := x.item(KindDatabase, "db_kv"); it.Attempts != want {
			t.Fatalf("try %d: %+v", want, it)
		}
	}
	// A restart carries on where it was.
	before := x.g.State()
	x.start()
	x.w.log = nil
	x.tick(1)
	if after := x.g.State(); after.Phase != before.Phase || len(after.Items) != len(before.Items) || x.w.count("claim") != 0 || x.w.count("rebuild db_pg") != 0 {
		t.Errorf("after a restart: %+v %v", after, x.w.log)
	}
	// Repaired, it finishes.
	x.w.dbState["db_kv"] = &fakeDB{healthy: true, backedUp: true}
	x.w.serving["svc_blog"] = true
	x.now = x.now.Add(2 * time.Hour)
	x.tick(6)
	s := x.g.State()
	if s.Active || s.FinishedAt == nil || s.Phase != PhaseDone || x.ended != 1 {
		t.Fatalf("finished: %+v (ended %d)", s, x.ended)
	}
	if x.g.Held(HoldPrune) || !slices.Contains(s.Manual, "point shop.example.org at 203.0.113.50") || !slices.Contains(s.DNSChanged, "app.example.com") {
		t.Errorf("report: %+v", s)
	}
	x.tick(2)
	if x.ended != 1 {
		t.Error("finished twice")
	}
}

func TestRecoveryWaitsForNodes(t *testing.T) {
	x := newRig(t, false)
	x.w.plan["db_pg"] = dbs.Plan{Action: dbs.ActionWait, Waiting: []string{"worker-1"}}
	x.w.plan["db_kv"] = dbs.Plan{Action: dbs.ActionFailover, Primary: 1}
	x.w.report = dbs.NodeReport{Connected: map[string]bool{"node_1": true}, All: []string{"node_1", "node_2"}}
	x.tick(4)
	if it := x.item(KindDatabase, "db_pg"); it.State != ItemWaiting || !strings.Contains(it.Detail, "worker-1") {
		t.Errorf("waiting: %+v", it)
	}
	if x.w.count("survivor db_kv 1") != 1 || x.item(KindDatabase, "db_kv").State != ItemRecovering {
		t.Errorf("failover: %v", x.w.log)
	}
	x.now = x.now.Add(11 * time.Minute)
	x.tick(2)
	if x.w.count("rebuild db_pg") != 1 {
		t.Errorf("after the wait: %v", x.w.log)
	}
}

// A service is started only once the servers that run it have found this
// controller: started before, they count as gone and its containers are
// replaced.
func TestRecoveryWaitsForTheServersOfAService(t *testing.T) {
	x := newRig(t, false)
	x.w.services = []Service{
		{ID: "svc_web", Name: "web", Desired: 1, Nodes: []Node{{ID: "node_1", Name: "ctl-0"}, {ID: "node_2", Name: "w1"}}},
		{ID: "svc_lost", Name: "lost", Desired: 1, Nodes: []Node{{ID: "node_3", Name: "w2"}}},
	}
	x.w.report = dbs.NodeReport{All: []string{"node_1", "node_2", "node_3"}, Connected: map[string]bool{"node_1": true}}
	x.tick(4)
	if _, held := x.g.ServiceHeld(context.Background(), "svc_web"); !held || x.w.count("enqueue svc_web") != 0 {
		t.Fatalf("started before w1 was here: %v", x.w.log)
	}
	if it := x.item(KindService, "svc_web"); it.Detail != "waiting for w1, which runs it" {
		t.Errorf("web: %+v", it)
	}
	x.w.report.Connected = map[string]bool{"node_1": true, "node_2": true}
	x.tick(1)
	if x.w.count("enqueue svc_web") != 1 || x.w.count("enqueue svc_lost") != 0 {
		t.Fatalf("with w1 back: %v", x.w.log)
	}
	// A server that does not return is replaced, as at any other time.
	x.now = x.now.Add(followWait)
	x.tick(1)
	if x.w.count("enqueue svc_lost") != 1 {
		t.Errorf("after the wait: %v", x.w.log)
	}
}

func TestRecoveryImages(t *testing.T) {
	x := newRig(t, false)
	x.w.missing["svc_api"], x.w.builds["svc_api"] = true, true
	x.w.missing["svc_blog"] = true // pushed by hand: nobody can bring it back
	x.w.dbState["db_pg"] = &fakeDB{healthy: true, backedUp: true}
	x.w.dbState["db_kv"] = &fakeDB{healthy: true, backedUp: true}
	x.tick(6)
	if x.w.count("build svc_api") != 1 {
		t.Fatalf("builds: %v", x.w.log)
	}
	if _, held := x.g.ServiceHeld(context.Background(), "svc_api"); !held {
		t.Error("api started without its image")
	}
	if it := x.item(KindImage, "svc_blog"); it.State != ItemFailed || !strings.Contains(it.Detail, "push it again") {
		t.Errorf("blog's image: %+v", it)
	}
	if _, held := x.g.ServiceHeld(context.Background(), "svc_blog"); held {
		t.Error("blog stays held for an image only a person can bring back")
	}
	x.w.missing["svc_api"] = false
	x.w.serving = map[string]bool{"svc_api": true, "svc_blog": false, "svc_report": true}
	x.tick(4)
	if it := x.item(KindImage, "svc_api"); it.State != ItemDone {
		t.Errorf("api's image: %+v", it)
	}
	// A service that never serves does not keep the recovery open for ever.
	x.now = x.now.Add(31 * time.Minute)
	x.tick(2)
	if it := x.item(KindService, "svc_blog"); it.State != ItemDone || !strings.Contains(it.Detail, "not serving") {
		t.Errorf("blog: %+v", it)
	}
	if x.g.Active() {
		t.Errorf("not finished: %+v", x.g.State().Items)
	}
}

func TestRecoveryRetryByAPerson(t *testing.T) {
	ctx := context.Background()
	x := newRig(t, false)
	x.w.dbState["db_pg"].err = errors.New("the archive is corrupt")
	x.tick(4)
	if x.item(KindDatabase, "db_pg").State != ItemFailed {
		t.Fatal("not failed")
	}
	x.w.dbState["db_pg"].err = nil
	to := x.now.Add(-24 * time.Hour)
	if err := x.r.Retry(ctx, "db_pg", &to); err != nil {
		t.Fatal(err)
	}
	x.w.log = nil
	x.tick(1)
	if x.w.count("rebuild db_pg to "+to.Format(time.RFC3339)) != 1 {
		t.Errorf("to a moment: %v", x.w.log)
	}
	if err := x.r.Retry(ctx, "db_nope", nil); err == nil {
		t.Error("an unknown item")
	}
	x.w.dbState["db_pg"] = &fakeDB{healthy: true, backedUp: true}
	x.tick(3)
	if err := x.r.Retry(ctx, "db_pg", nil); err == nil {
		t.Error("a recovered item was started again")
	}
}

func TestRecoveryDrill(t *testing.T) {
	x := newRig(t, true)
	x.w.missing["svc_blog"] = true
	x.w.dbState["db_pg"] = &fakeDB{healthy: true}
	x.w.dbState["db_kv"] = &fakeDB{err: errors.New("the snapshot is damaged")}
	x.tick(8)
	s := x.g.State()
	for _, no := range []string{"claim", "publish", "backup", "git dump", "dns", "build"} {
		if x.w.count(no) != 0 {
			t.Errorf("a drill did %q: %v", no, x.w.log)
		}
	}
	if !s.Active || s.FinishedAt == nil || x.ended != 0 {
		t.Fatalf("a drill ends but keeps its holds: %+v", s)
	}
	if x.item(KindDatabase, "db_pg").State != ItemDone || x.item(KindDatabase, "db_kv").State != ItemFailed {
		t.Errorf("databases: %+v", s.Items)
	}
	if x.item(KindService, "svc_api").State != ItemDone || x.item(KindService, "svc_blog").State != ItemFailed {
		t.Errorf("services: %+v", s.Items)
	}
	if _, held := x.g.ServiceHeld(context.Background(), "svc_api"); !held {
		t.Error("a drill released a service")
	}
}

// Waiting for the platform, the recovery has an etcd that cannot come back
// started anew: nodes count as gone after the wait, in a drill at once.
func TestRecoveryReplacesALostEtcd(t *testing.T) {
	x := newRig(t, false)
	x.w.report = dbs.NodeReport{Connected: map[string]bool{"node_1": true}, All: []string{"node_1", "node_2"}}
	x.w.readyErr = errors.New("waiting for the platform etcd")
	x.tick(2)
	if x.w.count("etcd gone=0") != 2 {
		t.Fatalf("at first: %v", x.w.log)
	}
	x.now = x.now.Add(11 * time.Minute)
	x.tick(1)
	if x.w.count("etcd gone=1") != 1 {
		t.Errorf("after the wait: %v", x.w.log)
	}
	d := newRig(t, true)
	d.w.report = x.w.report
	d.w.readyErr = x.w.readyErr
	d.tick(1)
	if d.w.count("etcd gone=1") != 1 {
		t.Errorf("a drill: %v", d.w.log)
	}
}

func (w *fakeWorld) KeepData(_ context.Context, id string) error {
	w.note("keep %s", id)
	return nil
}

// What has nothing in the storage is reported lost and does not keep the
// recovery open; its users start.
func TestRecoveryWithNothingToRestore(t *testing.T) {
	x := newRig(t, false)
	x.w.startErr = map[string]error{"db_pg": fmt.Errorf("orders: %w: no backups were set up", backup.ErrNothingToRestore)}
	x.w.dbState["db_kv"] = &fakeDB{healthy: true, backedUp: true}
	x.w.gitErr = fmt.Errorf("%w: no dump", backup.ErrNothingToRestore)
	x.w.serving = map[string]bool{"svc_api": true, "svc_blog": true, "svc_report": true}
	x.tick(8)
	s := x.g.State()
	for _, it := range []Item{x.item(KindDatabase, "db_pg"), x.item(KindGitServer, KindGitServer)} {
		if it.State != ItemLost || it.RetryAt != nil || it.Detail == "" {
			t.Errorf("%+v", it)
		}
	}
	if s.Active || x.ended != 1 || x.item(KindService, "svc_api").State != ItemDone {
		t.Errorf("finished %v: %+v", !s.Active, s.Items)
	}
}

func TestRecoveryRetriesOnlyWhatFailed(t *testing.T) {
	ctx := context.Background()
	x := newRig(t, false)
	x.w.dbState["db_pg"].healthy = true
	x.tick(3)
	if x.item(KindDatabase, "db_pg").State != ItemVerifying {
		t.Fatalf("%+v", x.item(KindDatabase, "db_pg"))
	}
	to := x.now.Add(-time.Hour)
	if err := x.r.Retry(ctx, "db_pg", &to); err == nil {
		t.Error("a database that is up was restored again")
	}
}

// A DNS provider that keeps failing becomes something for the person to do.
func TestRecoveryGivesUpOnDNS(t *testing.T) {
	x := newRig(t, false)
	x.w.dnsErr = errors.New("the token was revoked")
	x.w.dbState["db_pg"] = &fakeDB{healthy: true, backedUp: true}
	x.w.dbState["db_kv"] = &fakeDB{healthy: true, backedUp: true}
	x.w.serving = map[string]bool{"svc_api": true, "svc_blog": true, "svc_report": true}
	x.tick(3)
	if x.w.count("dns failed") != 1 {
		t.Fatalf("tried every step: %v", x.w.log)
	}
	for range 6 {
		x.now = x.now.Add(2 * time.Minute)
		x.tick(2)
	}
	s := x.g.State()
	if x.w.count("dns failed") != 5 || !s.DNSDone || s.Active || len(s.Manual) != 1 || !strings.Contains(s.Manual[0], "revoked") {
		t.Errorf("%d tries, %+v", x.w.count("dns failed"), s)
	}
}

// Where the data survived or servers did not return, the report says so.
func TestRecoveryReportsOlderData(t *testing.T) {
	x := newRig(t, false)
	x.w.plan["db_pg"] = dbs.Plan{Action: dbs.ActionRestore, Absent: []string{"worker-1 (volume syncloud-db-db_pg-m0)"}}
	x.w.plan["db_kv"] = dbs.Plan{Action: dbs.ActionNone}
	x.w.dbState["db_pg"] = &fakeDB{healthy: true, backedUp: true}
	x.tick(6)
	if it := x.item(KindDatabase, "db_pg"); it.State != ItemDone || !strings.Contains(it.Detail, "worker-1") || !strings.Contains(it.Detail, "newer") {
		t.Errorf("%+v", it)
	}
	if x.w.count("keep db_kv") != 1 {
		t.Errorf("a survivor's old rebuild is not settled: %v", x.w.log)
	}
}
