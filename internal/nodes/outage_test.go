package nodes

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/store"
)

type outageFixture struct {
	t       *testing.T
	st      *store.Store
	r       *Registry
	now     time.Time
	remote  []string
	online  bool
	answers map[string]bool
}

// newOutage is a cluster of the controller's node and remote others, all
// connected and reporting.
func newOutage(t *testing.T, remote int) *outageFixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := &outageFixture{t: t, st: st, now: time.Now(), online: true, answers: map[string]bool{}}
	names := []string{"ctl-0"}
	for i := range remote {
		names = append(names, "w"+string(rune('1'+i)))
		f.remote = append(f.remote, "node_w"+string(rune('1'+i)))
	}
	for _, name := range names {
		id := "node_" + name
		if _, err := st.W.ExecContext(ctx, `INSERT INTO nodes (id, name, status, cert_serial, created_at, status_at) VALUES (?, ?, 'pending', ?, ?, ?)`,
			id, name, "s-"+name, f.now.Unix(), f.now.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	f.load()
	for _, name := range names {
		f.r.Connected(ctx, "node_"+name, Info{})
	}
	return f
}

// load starts a registry on the fixture's store, as a controller start does.
func (f *outageFixture) load() {
	f.t.Helper()
	f.r = NewRegistry(f.st, events.NewBus(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	f.r.now = func() time.Time { return f.now }
	f.r.LocalName = "ctl-0"
	f.r.Online = func(context.Context) bool { return f.online }
	f.r.Answers = func(id string) bool { return f.answers[id] }
	if err := f.r.Load(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

// step moves the clock and runs checkTimeouts every 5 s; nodes in alive keep
// reporting.
func (f *outageFixture) step(d time.Duration, alive ...string) {
	ctx := context.Background()
	for end := f.now.Add(d); f.now.Before(end); {
		f.now = f.now.Add(5 * time.Second)
		for _, id := range alive {
			if id == "ctl-0" {
				id = "node_ctl-0"
			}
			f.r.Heartbeat(ctx, id, Metrics{})
		}
		f.r.checkTimeouts(ctx)
	}
}

func (f *outageFixture) status(id string) string {
	v, _ := f.r.Get(id)
	return v.Status
}

func (f *outageFixture) wantHeld(want bool, ids ...string) {
	f.t.Helper()
	for _, id := range ids {
		if got := f.r.Held(id); got != want {
			f.t.Errorf("%s: held %v, want %v (status %s)", id, got, want, f.status(id))
		}
	}
}

func TestControllerOfflineHoldsEverything(t *testing.T) {
	f := newOutage(t, 3)
	f.online = false
	f.step(10*time.Minute, "ctl-0")
	for _, n := range f.remote {
		if f.status(n) != store.NodeNotReady || !f.r.Held(n) {
			t.Errorf("%s: status %s, held %v", n, f.status(n), f.r.Held(n))
		}
	}
	o, ok := f.r.Outage()
	if !ok || o.Reason != "controller-offline" {
		t.Errorf("outage %+v %v", o, ok)
	}
	if !slices.Equal(o.Nodes, []string{"w1", "w2", "w3"}) {
		t.Errorf("held names %v", o.Nodes)
	}
}

func TestNodesReallyGoneAreReleasedAfterAMinute(t *testing.T) {
	f := newOutage(t, 3) // online, nobody answers
	f.step(70*time.Second, "ctl-0")
	f.wantHeld(true, f.remote...)
	f.step(60*time.Second, "ctl-0")
	f.wantHeld(false, f.remote...)
	f.step(5*time.Minute, "ctl-0") // and they are not taken back
	f.wantHeld(false, f.remote...)
	if o, ok := f.r.Outage(); ok {
		t.Errorf("outage still reported: %+v", o)
	}
}

func TestNodeAnsweringOnTheMeshStaysHeld(t *testing.T) {
	f := newOutage(t, 3)
	f.answers["node_w2"] = true
	f.step(10*time.Minute, "ctl-0")
	f.wantHeld(true, "node_w2")
	f.wantHeld(false, "node_w1", "node_w3")
	if o, ok := f.r.Outage(); !ok || o.Reason != "agents-cannot-connect" || !slices.Equal(o.Nodes, []string{"w2"}) {
		t.Errorf("outage %+v %v", o, ok)
	}
}

func TestMinorityIsReplacedAsToday(t *testing.T) {
	f := newOutage(t, 3)
	f.online = false
	f.step(5*time.Minute, "ctl-0", "node_w2", "node_w3")
	if f.status("node_w1") != store.NodeNotReady {
		t.Fatalf("w1 is %s", f.status("node_w1"))
	}
	f.wantHeld(false, "node_w1")
}

// Two nodes in all: the only worker dies and its tasks must move to the
// controller.
func TestOnlyWorkerIsReleased(t *testing.T) {
	f := newOutage(t, 1)
	f.step(70*time.Second, "ctl-0")
	f.wantHeld(true, "node_w1")
	f.step(60*time.Second, "ctl-0")
	f.wantHeld(false, "node_w1")
}

func TestLongDeadNodesDoNotCount(t *testing.T) {
	f := newOutage(t, 5)
	f.online = false
	f.step(3*time.Minute, "ctl-0", "node_w3", "node_w4", "node_w5")
	f.now = f.now.Add(3 * 24 * time.Hour)
	f.step(time.Minute, "ctl-0", "node_w3", "node_w4", "node_w5")
	f.step(5*time.Minute, "ctl-0", "node_w4", "node_w5")
	f.wantHeld(false, "node_w1", "node_w2", "node_w3")

	// The same after a controller restart, before anyone reconnected.
	f.load()
	f.step(5*time.Minute, "ctl-0", "node_w4", "node_w5")
	f.wantHeld(false, "node_w1", "node_w2", "node_w3")
}

func TestRestartHoldsAgain(t *testing.T) {
	f := newOutage(t, 3)
	f.online = false
	f.step(5*time.Minute, "ctl-0")
	f.now = f.now.Add(time.Minute)
	f.load()
	f.wantHeld(true, f.remote...) // before the first check, which may come after a reconcile
	f.step(5*time.Minute, "ctl-0")
	f.wantHeld(true, f.remote...)
}

func TestReturnEndsTheOutage(t *testing.T) {
	f := newOutage(t, 3)
	f.online = false
	f.step(5*time.Minute, "ctl-0")
	f.step(10*time.Second, "ctl-0", "node_w1", "node_w2", "node_w3")
	f.wantHeld(false, f.remote...)
	if o, ok := f.r.Outage(); ok {
		t.Errorf("outage still reported: %+v", o)
	}
}
