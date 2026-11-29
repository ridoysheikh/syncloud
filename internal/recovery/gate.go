package recovery

import (
	"context"
	"slices"
	"sync"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// While a recovery runs, everything that acts on data or on the outside world
// is held. Items are released one at a time as they are recovered.

// What the gate can hold.
const (
	HoldJobs       = "jobs"
	HoldAutoscale  = "autoscale"
	HoldRebalance  = "rebalance"
	HoldImageWatch = "imagewatch" // new images and commits deploy nothing
	HoldPools      = "pools"
	HoldRegMaint   = "regmaint"
	HoldProtect    = "protect"
	HoldPrune      = "prune" // nothing old is removed from the storage
	HoldNotify     = "notify"
	HoldCleanup    = "cleanup" // containers and volumes nobody here knows stay
	HoldBuilds     = "builds"  // held in a drill only: recovery rebuilds images
)

// Item kinds the gate looks up.
const (
	KindDatabase  = "database"
	KindService   = "service"
	KindGitServer = "gitserver"
)

// Gate says what is held. A nil gate holds nothing. It is the only writer of
// the recovery state while the controller runs.
type Gate struct {
	st *store.Store
	mu sync.RWMutex
	s  State
}

// NewGate reads the recovery state.
func NewGate(ctx context.Context, st *store.Store) (*Gate, error) {
	s, _, err := LoadState(ctx, st)
	if err != nil {
		return nil, err
	}
	return &Gate{st: st, s: s}, nil
}

func clone(s State) State {
	s.Items = slices.Clone(s.Items)
	if s.Move != nil {
		m := *s.Move
		s.Move = &m
	}
	return s
}

// State is a copy of the recovery's progress.
func (g *Gate) State() State {
	if g == nil {
		return State{}
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return clone(g.s)
}

// Update changes the state and saves it.
func (g *Gate) Update(ctx context.Context, change func(*State)) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	next := clone(g.s)
	change(&next)
	if err := SaveState(ctx, g.st, next); err != nil {
		return err
	}
	g.s = next
	return nil
}

// read returns whether a recovery is active, whether it is a drill, and an
// item's state ("" when it has none yet).
func (g *Gate) read(kind, id string) (active, drill bool, it Item) {
	if g == nil {
		return false, false, it
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	for _, x := range g.s.Items {
		if x.Kind == kind && x.ID == id {
			it = x
			break
		}
	}
	return g.s.Active, g.s.Drill, it
}

// Active reports whether a recovery is running.
func (g *Gate) Active() bool {
	active, _, _ := g.read("", "")
	return active
}

// Drill reports whether it is a rehearsal.
func (g *Gate) Drill() bool {
	active, drill, _ := g.read("", "")
	return active && drill
}

// Held reports whether a kind of work waits for the recovery.
func (g *Gate) Held(kind string) bool {
	active, drill, _ := g.read("", "")
	// Held in a drill only: a recovery builds missing images, and tells a
	// person what needs them.
	if kind == HoldBuilds || kind == HoldNotify {
		return active && drill
	}
	return active
}

// started: an item that is being recovered, or has been.
func started(state string) bool {
	return state == ItemRecovering || state == ItemVerifying || state == ItemDone || state == ItemLost
}

// DatabaseHeld: nothing is done with a database before its turn.
func (g *Gate) DatabaseHeld(id string) bool {
	active, _, it := g.read(KindDatabase, id)
	return active && !started(it.State)
}

// BackupHeld: an item is not backed up until its data is back, and never in
// a drill.
func (g *Gate) BackupHeld(kind, id string) bool {
	active, drill, it := g.read(kind, id)
	return active && (drill || (it.State != ItemVerifying && it.State != ItemDone && it.State != ItemLost))
}

// ServiceHeld reports whether a service must not be touched yet, and why.
func (g *Gate) ServiceHeld(_ context.Context, id string) (string, bool) {
	active, drill, it := g.read(KindService, id)
	switch {
	case !active:
		return "", false
	case drill && g.State().Move != nil:
		return "the move is being verified: services start once the cluster has switched", true
	case drill:
		return "a recovery drill starts no services", true
	case started(it.State):
		return "", false
	case it.Detail != "":
		return it.Detail, true
	}
	return "waiting for the recovery to reach it", true
}
