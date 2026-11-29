package recovery

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/move"
)

type fakeSwitch struct {
	w                    *fakeWorld
	state                string
	statusErr, commitErr error
	steps, problems      []string
}

func (f *fakeSwitch) Status(context.Context) (string, error) { return f.state, f.statusErr }
func (f *fakeSwitch) Commit(context.Context) error {
	f.w.note("commit")
	return f.commitErr
}
func (f *fakeSwitch) TakeOver() error { f.w.note("takeover"); return nil }
func (f *fakeSwitch) Report(_ context.Context, step, problem string) error {
	f.steps, f.problems = append(f.steps, step), append(f.problems, problem)
	return nil
}

// moveRig is a new server whose controller moved here: orders and the Git
// server came along, cache lives on a worker.
func moveRig(t *testing.T) (*rig, *fakeSwitch, *int) {
	t.Helper()
	x := newRig(t, true)
	err := x.g.Update(context.Background(), func(s *State) {
		s.Move = &Move{From: "https://old", Finals: []move.Final{
			{Kind: move.KindDatabase, ID: "db_pg", Name: "orders", LSN: "0/3000148"},
			{Kind: move.KindGit, ID: move.KindGit, Name: "Git server", Dump: "d.sgd"},
		}}
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSwitch{w: x.w, state: move.Ready}
	switched := new(int)
	x.start()
	x.r.Switch, x.r.Switched = f, func(context.Context) { *switched++ }
	return x, f, switched
}

// restored lets everything that moved come back.
func restored(x *rig) {
	x.w.dbState["db_pg"].healthy = true
	x.w.gitReady = true
}

func TestMoveVerifiesOnlyWhatMoved(t *testing.T) {
	x, _, _ := moveRig(t)
	x.w.missing["svc_api"] = true
	x.tick(2)
	var got []string
	for _, it := range x.g.State().Items {
		got = append(got, it.Kind+" "+it.ID)
	}
	if want := []string{"database db_pg", "gitserver gitserver"}; !slices.Equal(got, want) {
		t.Fatalf("items %v", got)
	}
	if x.w.count("rebuild db_pg") != 1 || x.w.count("git restore d.sgd") != 1 {
		t.Errorf("log %v", x.w.log)
	}
	for _, never := range []string{"claim", "publish", "dns", "commit", "enqueue", "build", "valkey", "backup", "git dump"} {
		if x.w.count(never) != 0 {
			t.Errorf("%s while verifying: %v", never, x.w.log)
		}
	}
}

func TestMoveDoesNotCommitOnMismatch(t *testing.T) {
	x, f, _ := moveRig(t)
	x.w.reachedErr = errors.New("the restored data ends at 0/3000000")
	x.tick(2)
	restored(x)
	x.tick(6)
	if x.w.count("reached db_pg 0/3000148") == 0 || x.w.count("commit") != 0 {
		t.Fatalf("log %v", x.w.log)
	}
	if it := x.item(KindDatabase, "db_pg"); it.State != ItemFailed || !strings.Contains(it.Detail, "0/3000000") {
		t.Errorf("item %+v", it)
	}
	if s := x.g.State(); !s.Drill || !s.Active {
		t.Errorf("state %+v", s)
	}
	if !slices.ContainsFunc(f.problems, func(p string) bool { return strings.Contains(p, "0/3000000") }) {
		t.Errorf("the old server was not told: %v", f.problems)
	}
	// Tried again later, and found complete.
	x.w.reachedErr = nil
	x.now = x.now.Add(retryEvery)
	x.tick(6)
	if x.w.count("commit") != 1 {
		t.Errorf("log %v", x.w.log)
	}
}

func TestMoveCommitFailureStaysADrill(t *testing.T) {
	x, f, switched := moveRig(t)
	f.commitErr = errors.New("a database failed over")
	x.tick(2)
	restored(x)
	x.tick(6)
	s := x.g.State()
	if !s.Drill || !strings.Contains(s.Problem, "failed over") || x.w.count("takeover") != 0 || x.w.count("claim") != 0 || *switched != 0 {
		t.Fatalf("state %+v, log %v", s, x.w.log)
	}
	f.commitErr = nil
	x.tick(3)
	if s := x.g.State(); s.Drill || x.w.count("takeover") != 1 {
		t.Errorf("state %+v, log %v", s, x.w.log)
	}
}

func TestMoveSwitches(t *testing.T) {
	x, _, switched := moveRig(t)
	x.tick(2)
	restored(x)
	x.w.plan["db_pg"] = dbs.Plan{Action: dbs.ActionRestore} // the volumes are not reported anew yet
	x.tick(10)
	s := x.g.State()
	if s.Drill || s.Move.SwitchedAt == nil || *switched != 1 {
		t.Fatalf("state %+v switched %d, log %v", s, *switched, x.w.log)
	}
	order := []string{"commit", "takeover", "claim", "publish"}
	at := -1
	for _, step := range order {
		i := slices.Index(x.w.log, step)
		if i <= at {
			t.Fatalf("%q out of order: %v", step, x.w.log)
		}
		at = i
	}
	if x.w.count("rebuild db_pg") != 1 || x.w.count("keep db_pg") != 1 {
		t.Errorf("the copied data is kept, not restored again: %v", x.w.log)
	}
	if x.w.count("git restore") != 1 || x.w.count("git dump") != 1 {
		t.Errorf("the Git server is loaded once and dumped after the switch: %v", x.w.log)
	}
	if x.w.count("valkey db_kv") != 1 || x.w.count("dns") != 1 {
		t.Errorf("the rest is recovered as usual: %v", x.w.log)
	}
	if it := x.item(KindService, "svc_blog"); it.ID == "" {
		t.Errorf("services are listed after the switch: %+v", x.g.State().Items)
	}
}

func TestMoveCancelled(t *testing.T) {
	for name, set := range map[string]func(*fakeSwitch){
		"cancelled there":    func(f *fakeSwitch) { f.state = move.Cancelled },
		"preparation failed": func(f *fakeSwitch) { f.state = move.Failed },
		"a new move there":   func(f *fakeSwitch) { f.statusErr = move.ErrToken },
	} {
		x, f, _ := moveRig(t)
		x.tick(2)
		set(f)
		x.now = x.now.Add(time.Minute)
		x.tick(1)
		restored(x)
		before := len(x.w.log)
		x.tick(6)
		s := x.g.State()
		if !s.Move.Cancelled || !s.Drill || !s.Active || !strings.Contains(s.Problem, "cancelled") {
			t.Errorf("%s: %+v", name, s)
		}
		if len(x.w.log) != before || x.w.count("commit") != 0 {
			t.Errorf("%s: work went on: %v", name, x.w.log[before:])
		}
	}
	// Not reaching the old server is no cancel.
	x, f, _ := moveRig(t)
	f.statusErr = errors.New("connection refused")
	x.tick(2)
	restored(x)
	x.tick(6)
	if s := x.g.State(); s.Move.Cancelled || x.w.count("commit") != 1 {
		t.Errorf("unreachable: %+v, log %v", s, x.w.log)
	}
}

// In a move no server is given up on: its data is the only copy.
func TestMoveWaitsForNodes(t *testing.T) {
	x, _, _ := moveRig(t)
	x.w.plan["db_kv"] = dbs.Plan{Action: dbs.ActionWait, Waiting: []string{"w1"}}
	x.w.report = dbs.NodeReport{All: []string{"node_1", "node_2"}, Connected: map[string]bool{"node_1": true}}
	x.tick(2)
	restored(x)
	x.tick(6)
	x.now = x.now.Add(24 * time.Hour)
	x.tick(3)
	if it := x.item(KindDatabase, "db_kv"); it.State != ItemWaiting || x.w.count("valkey db_kv") != 0 {
		t.Errorf("item %+v, log %v", it, x.w.log)
	}
}

// What was copied ahead of the switch is taken over, not restored.
func TestMoveAdoptsCopies(t *testing.T) {
	x, f, _ := moveRig(t)
	if err := x.g.Update(context.Background(), func(s *State) { s.Move.Copied = map[string]string{"db_pg": "0/4000000"} }); err != nil {
		t.Fatal(err)
	}
	x.tick(2)
	if x.w.count("adopt db_pg 0/4000000") != 1 || x.w.count("rebuild db_pg") != 0 || x.w.count("survivor db_pg") != 0 {
		t.Fatalf("log %v", x.w.log)
	}
	// Still shown to have everything before the switch.
	restored(x)
	x.tick(6)
	if x.w.count("reached db_pg 0/3000148") != 1 || x.w.count("commit") != 1 {
		t.Fatalf("log %v", x.w.log)
	}
	// After it, the data is kept as it is.
	x.tick(6)
	if x.w.count("adopt db_pg") != 1 || x.w.count("rebuild db_pg") != 0 || f.w.count("commit") != 1 {
		t.Errorf("after the switch: %v", x.w.log)
	}
}
