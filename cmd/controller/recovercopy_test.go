package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/move"
	"github.com/ridoysheikh/syncloud/internal/precopy"
	"github.com/ridoysheikh/syncloud/internal/recovery"
)

// copyWorld fakes the old controller and the copies on this server.
type copyWorld struct {
	calls []string
	said  []string
	now   time.Time

	state     string
	positions []map[string]string // one per look; the last repeats
	busy      int                 // Prepare is refused this many times
	statusErr error

	specs    []dbs.CopySpec
	specsErr error
	imageErr map[string]error
	startErr map[string]error
	stopErr  map[string]error
	progress map[string][]precopy.State // per copy; the last repeats
	onLook   func(w *copyWorld)
}

func newCopyWorld() *copyWorld {
	return &copyWorld{now: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), state: move.Waiting,
		positions: []map[string]string{{"db_1": "2/0"}},
		specs:     []dbs.CopySpec{{ID: "db_1", Name: "orders", Version: "18"}},
		progress:  map[string][]precopy.State{}, imageErr: map[string]error{}, startErr: map[string]error{}, stopErr: map[string]error{}}
}

func (w *copyWorld) did(format string, a ...any) {
	w.calls = append(w.calls, fmt.Sprintf(format, a...))
}

func (w *copyWorld) Status(context.Context) (move.Status, error) {
	if w.onLook != nil {
		w.onLook(w)
	}
	s := move.Status{Move: move.View{State: w.state}}
	if w.statusErr != nil {
		return s, w.statusErr
	}
	if w.state == move.Copying && len(w.positions) > 0 {
		s.Positions = w.positions[0]
		if len(w.positions) > 1 {
			w.positions = w.positions[1:]
		}
	}
	return s, nil
}
func (w *copyWorld) Copy(_ context.Context, a string) error {
	w.did("copy %s", a)
	w.state = move.Copying
	return nil
}
func (w *copyWorld) Prepare(_ context.Context, a string) error {
	w.did("prepare")
	if w.busy > 0 {
		w.busy--
		return &move.ChecksError{Problems: []string{"a build is under way"}}
	}
	w.state = move.Ready
	return nil
}
func (w *copyWorld) Report(_ context.Context, step, _ string) error { return nil }

func (w *copyWorld) Clear(context.Context) error { w.did("clear"); return nil }
func (w *copyWorld) Start(_ context.Context, s dbs.CopySpec) error {
	w.did("start %s", s.ID)
	return w.startErr[s.ID]
}
func (w *copyWorld) Progress(_ context.Context, s dbs.CopySpec) (precopy.State, error) {
	w.now = w.now.Add(time.Minute)
	list := w.progress[s.ID]
	if len(list) == 0 {
		return precopy.State{Running: true}, nil
	}
	if len(list) > 1 {
		w.progress[s.ID] = list[1:]
	}
	return list[0], nil
}
func (w *copyWorld) Stop(_ context.Context, s dbs.CopySpec) error {
	w.did("stop %s", s.ID)
	return w.stopErr[s.ID]
}
func (w *copyWorld) Discard(_ context.Context, s dbs.CopySpec) error {
	w.did("discard %s", s.ID)
	return nil
}

func at(lsn string) precopy.State {
	return precopy.State{Running: true, LSN: lsn, Mark: "replayed " + lsn}
}

func (w *copyWorld) run() *copying {
	c := newCopying(w, copyTools{
		copier: w,
		plan: func(_ context.Context, _ recovery.Candidate, _ string, ids []string) (copyPlan, error) {
			w.did("plan %s", strings.Join(ids, ","))
			return copyPlan{Specs: w.specs, Pull: []string{"traefik:1"}}, w.specsErr
		},
		image: func(_ context.Context, v string) error { w.did("image %s", v); return w.imageErr[v] },
		pull:  func(_ context.Context, ref string) error { return errors.New("offline") },
	})
	c.poll, c.stall, c.finalWait = time.Millisecond, 10*time.Minute, 5*time.Minute
	c.now = func() time.Time { return w.now }
	c.say = func(format string, a ...any) { w.said = append(w.said, fmt.Sprintf(format, a...)) }
	return c
}

func (w *copyWorld) saidThat(part string) bool {
	return slices.ContainsFunc(w.said, func(s string) bool { return strings.Contains(s, part) })
}

func (w *copyWorld) count(call string) (n int) {
	for _, c := range w.calls {
		if c == call {
			n++
		}
	}
	return n
}

func TestCopyThenSwitch(t *testing.T) {
	ctx := context.Background()
	w := newCopyWorld()
	// Fetching, then 4 GiB behind, then within one WAL segment.
	w.progress["db_1"] = []precopy.State{{Running: true, Mark: "copied 100"}, at("1/0"), at("1/FF000000")}
	c := w.run()
	if err := c.ahead(ctx, recovery.Candidate{}, "key", "203.0.113.50"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.calls, []string{"copy 203.0.113.50", "plan db_1", "image 18", "start db_1"}) {
		t.Errorf("calls %v", w.calls)
	}
	if got := w.progress["db_1"]; len(got) != 1 {
		t.Errorf("it went on before the copy caught up: %v", got)
	}
	if !w.saidThat("orders: the copy is up to date") {
		t.Errorf("said %v", w.said)
	}
	// Something busy on the old server: asked again, the copy kept.
	w.calls, w.busy = nil, 2
	if err := c.switchOver(ctx, "203.0.113.50"); err != nil {
		t.Fatal(err)
	}
	if w.count("prepare") != 3 || w.count("discard db_1") != 0 || !w.saidThat("a build is under way") {
		t.Errorf("calls %v, said %v", w.calls, w.said)
	}
	// Stopped only once it has the last write.
	w.calls = nil
	w.progress["db_1"] = []precopy.State{at("2/0"), at("2/200")}
	got := c.finish(ctx, []move.Final{{Kind: move.KindDatabase, ID: "db_1", LSN: "2/100"}, {Kind: move.KindGit, ID: move.KindGit}})
	if len(got) != 1 || got["db_1"] != "2/200" || !slices.Equal(w.calls, []string{"stop db_1"}) || len(w.progress["db_1"]) != 1 {
		t.Errorf("copied %v, calls %v", got, w.calls)
	}
}

func TestCopyCancelled(t *testing.T) {
	w := newCopyWorld()
	looks := 0
	w.onLook = func(w *copyWorld) {
		if looks++; looks == 3 {
			w.state = move.Cancelled
		}
	}
	w.progress["db_1"] = []precopy.State{at("1/0")}
	err := w.run().ahead(context.Background(), recovery.Candidate{}, "key", "a")
	if err == nil || !strings.Contains(err.Error(), "cancelled") || !strings.Contains(err.Error(), "carries on") {
		t.Fatalf("%v", err)
	}
	// The command removes the copies (TestRecoverMoveFrom).
	if w.count("prepare") != 0 {
		t.Errorf("calls %v", w.calls)
	}
}

// A copy is an optimisation: whatever goes wrong with one, the move goes on
// and that database is restored during the switch.
func TestCopyThatCannotWork(t *testing.T) {
	for name, setup := range map[string]func(*copyWorld){
		"no plan":           func(w *copyWorld) { w.specsErr = errors.New("boom") },
		"no image":          func(w *copyWorld) { w.imageErr["18"] = errors.New("boom") },
		"it does not start": func(w *copyWorld) { w.startErr["db_1"] = errors.New("boom") },
		"it stops": func(w *copyWorld) {
			w.progress["db_1"] = []precopy.State{{Running: false, Said: "disk full"}}
		},
		"it gets nowhere": func(w *copyWorld) { w.progress["db_1"] = []precopy.State{at("1/0")} },
		"it stops moving by way of the storage": func(w *copyWorld) {
			w.positions = []map[string]string{{"db_1": "2/0"}, {}}
			w.progress["db_1"] = []precopy.State{at("1/0")}
		},
	} {
		w := newCopyWorld()
		setup(w)
		c := w.run()
		if err := c.ahead(context.Background(), recovery.Candidate{}, "key", "a"); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(c.active) != 0 || !w.saidThat("restored during the switch") {
			t.Errorf("%s: %d copies left, said %v", name, len(c.active), w.said)
		}
		if w.count("start db_1") == 1 && w.count("discard db_1") != 1 {
			t.Errorf("%s: not removed: %v", name, w.calls)
		}
		if got := c.finish(context.Background(), []move.Final{{Kind: move.KindDatabase, ID: "db_1", LSN: "2/100"}}); len(got) != 0 {
			t.Errorf("%s: used anyway: %v", name, got)
		}
	}
}

// An old controller that cannot say where the writes are is not a reason to
// give a copy up.
func TestCopyWaitsForPositions(t *testing.T) {
	w := newCopyWorld()
	w.positions = []map[string]string{{"db_1": "2/0"}, nil, nil, {"db_1": "2/0"}}
	w.progress["db_1"] = []precopy.State{at("2/0")}
	c := w.run()
	if err := c.ahead(context.Background(), recovery.Candidate{}, "key", "a"); err != nil {
		t.Fatal(err)
	}
	if len(c.active) != 1 || w.count("discard db_1") != 0 {
		t.Errorf("calls %v, said %v", w.calls, w.said)
	}
}

func TestNothingToCopy(t *testing.T) {
	w := newCopyWorld()
	w.positions, w.specs = []map[string]string{{}}, nil
	c := w.run()
	if err := c.ahead(context.Background(), recovery.Candidate{}, "key", "a"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.calls, []string{"copy a", "plan "}) {
		t.Errorf("calls %v", w.calls)
	}
}

func TestCopyNotFinished(t *testing.T) {
	final := []move.Final{{Kind: move.KindDatabase, ID: "db_1", LSN: "2/100"}}
	for name, c := range map[string]struct {
		finals []move.Final
		setup  func(*copyWorld)
	}{
		"never reaches the last write": {final, func(w *copyWorld) { w.progress["db_1"] = []precopy.State{at("2/0")} }},
		"stops before it":              {final, func(w *copyWorld) { w.progress["db_1"] = []precopy.State{{LSN: "2/0"}} }},
		"does not stop cleanly": {final, func(w *copyWorld) {
			w.progress["db_1"] = []precopy.State{at("2/200")}
			w.stopErr["db_1"] = errors.New("exit 137")
		}},
		"its database did not move": {nil, func(w *copyWorld) { w.progress["db_1"] = []precopy.State{at("2/200")} }},
	} {
		w := newCopyWorld()
		w.progress["db_1"] = []precopy.State{at("2/0")}
		run := w.run()
		if err := run.ahead(context.Background(), recovery.Candidate{}, "key", "a"); err != nil {
			t.Fatal(err)
		}
		c.setup(w)
		if got := run.finish(context.Background(), c.finals); len(got) != 0 || w.count("discard db_1") != 1 {
			t.Errorf("%s: %v, calls %v", name, got, w.calls)
		}
	}
}

// The final backup has the last word: a copy of a database that failed over
// while it was made, or that now lives elsewhere, is not used.
func TestCopiesAreConfirmedByTheFinalBackup(t *testing.T) {
	two := []dbs.CopySpec{{ID: "db_1", Name: "orders", Version: "18", Volume: "v1", LastFailover: 4}, {ID: "db_2", Name: "logs", Version: "18", Volume: "v2"}}
	for name, c := range map[string]struct {
		final []dbs.CopySpec
		err   error
		keep  []string
	}{
		"unchanged":      {two, nil, []string{"db_1", "db_2"}},
		"failed over":    {[]dbs.CopySpec{{ID: "db_1", Volume: "v1", LastFailover: 9}, two[1]}, nil, []string{"db_2"}},
		"another volume": {[]dbs.CopySpec{two[0], {ID: "db_2", Volume: "v3"}}, nil, []string{"db_1"}},
		"gone":           {two[:1], nil, []string{"db_1"}},
		"cannot be read": {nil, errors.New("boom"), nil},
	} {
		w := newCopyWorld()
		w.specs, w.positions = two, []map[string]string{{"db_1": "2/0", "db_2": "2/0"}}
		w.progress["db_1"], w.progress["db_2"] = []precopy.State{at("2/0")}, []precopy.State{at("2/0")}
		run := w.run()
		if err := run.ahead(context.Background(), recovery.Candidate{}, "key", "a"); err != nil {
			t.Fatal(err)
		}
		copied := run.finish(context.Background(), []move.Final{{Kind: move.KindDatabase, ID: "db_1", LSN: "2/0"}, {Kind: move.KindDatabase, ID: "db_2", LSN: "2/0"}})
		w.specs, w.specsErr, w.calls = c.final, c.err, nil
		got := run.confirm(context.Background(), recovery.Candidate{}, "key", copied)
		if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, c.keep) {
			t.Errorf("%s: kept %v, want %v", name, keys, c.keep)
		}
		if n := w.count("discard db_1") + w.count("discard db_2"); n != 2-len(c.keep) {
			t.Errorf("%s: calls %v", name, w.calls)
		}
	}
}
