package recovery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/move"
)

// A planned move (Phase 29d) is a recovery that starts as a drill limited to
// what was copied from the old server. Once all of it is shown to be whole,
// the old controller hands the cluster over and the recovery goes on as a
// real one.

// verifying: the old controller still owns the cluster.
func (s State) verifying() bool { return s.Move != nil && s.Drill }

// final is where something that moved stopped on the old server.
func (s State) final(id string) (move.Final, bool) {
	if s.Move == nil {
		return move.Final{}, false
	}
	i := slices.IndexFunc(s.Move.Finals, func(f move.Final) bool { return f.ID == id })
	if i < 0 {
		return move.Final{}, false
	}
	return s.Move.Finals[i], true
}

// copied is how far the copy made of a database got ("" when there is none).
func (s State) copied(id string) string {
	if s.Move == nil {
		return ""
	}
	return s.Move.Copied[id]
}

// movedItems are what has to be shown whole before the switch.
func (r *Runner) movedItems(s State, databases []dbs.RecoveryDatabase) ([]Item, error) {
	var out []Item
	for _, f := range s.Move.Finals {
		switch f.Kind {
		case move.KindDatabase:
			if !slices.ContainsFunc(databases, func(d dbs.RecoveryDatabase) bool { return d.ID == f.ID }) {
				return nil, fmt.Errorf("database %s moved but is not in the backup", f.Name)
			}
			out = append(out, Item{Kind: KindDatabase, ID: f.ID, Name: f.Name, State: ItemWaiting})
		case move.KindGit:
			if !r.Git.Enabled() {
				return nil, errors.New("the Git server moved but is off in the backup")
			}
			out = append(out, Item{Kind: KindGitServer, ID: KindGitServer, Name: "Git server", State: ItemWaiting})
		}
	}
	return out, nil
}

const moveCancelled = "the move was cancelled on the old server: nothing was taken over. Remove SynCloud from this server before using it again"

// watchMove asks the old controller whether the move goes on, and tells it
// how this server is doing. It reports false when the move is over.
func (r *Runner) watchMove(ctx context.Context, s State) bool {
	if r.Switch == nil {
		return false
	}
	if !r.looked.IsZero() && r.clock().Sub(r.looked) < moveLook {
		return true
	}
	r.looked = r.clock()
	lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	state, err := r.Switch.Status(lctx)
	// A token that no longer works: another move was started there.
	gone := errors.Is(err, move.ErrToken) || errors.Is(err, move.ErrOtherServer) || errors.Is(err, move.ErrExpired)
	switch {
	case gone:
	case err != nil:
		r.Log.Warn("ask the old controller about the move", "err", err)
		return true
	case state == move.Preparing || state == move.Ready || state == move.Committed:
		step, problem := progress(s)
		if err := r.Switch.Report(lctx, step, problem); err != nil {
			r.Log.Debug("report to the old controller", "err", err)
		}
		return true
	}
	r.Log.Warn("the move is over on the old controller", "state", state, "err", err)
	r.update(ctx, func(s *State) { s.Move.Cancelled, s.Problem = true, moveCancelled })
	return false
}

// progress is a line about the copying, and what is wrong with it.
func progress(s State) (step, problem string) {
	done := 0
	problem = s.Problem
	for _, it := range s.Items {
		if it.State == ItemDone {
			done++
		}
		if problem == "" && (it.State == ItemFailed || it.State == ItemLost) {
			problem = it.Name + ": " + it.Detail
		}
	}
	if len(s.Items) == 0 {
		return "starting", problem
	}
	return fmt.Sprintf("copied and verified %d of %d", done, len(s.Items)), problem
}

// switchOver has the old controller hand the cluster over, and carries on as
// the recovery of the whole cluster.
func (r *Runner) switchOver(ctx context.Context) {
	if err := r.Switch.Commit(ctx); err != nil {
		r.problem(ctx, fmt.Errorf("take the cluster over: %w", err))
		return
	}
	if err := r.Switch.TakeOver(); err != nil {
		r.problem(ctx, fmt.Errorf("take the cluster over: %w", err))
		return
	}
	at := r.clock()
	r.update(ctx, func(s *State) {
		s.Drill, s.Move.SwitchedAt, s.Phase, s.Items, s.Problem = false, &at, PhaseClaim, nil, ""
		s.AddressedAt, s.DNSDone, s.DNSChanged, s.Manual = time.Time{}, false, nil, nil
	})
	r.Log.Info("the cluster is this controller's now")
	if r.Switched != nil {
		r.Switched(ctx)
	}
}
