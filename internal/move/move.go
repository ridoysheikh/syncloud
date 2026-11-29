// Package move hands a cluster over to a new server (Phase 29d). On the old
// controller it stops only the writes that live on this server, records where
// each of them stopped, backs the controller up and waits for the new server
// to verify its copy. Until the new server commits, a cancel gives everything
// back; from then on this controller is retired.
package move

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// SettingState is where the move is kept. It travels in the controller's
// backup; a restored controller forgets it.
const SettingState = "cluster.move"

// States of a move.
const (
	Waiting   = "waiting"   // for the new server
	Copying   = "copying"   // it copies the databases ahead; nothing is stopped
	Preparing = "preparing" // stopping writes
	Ready     = "ready"     // the new server restores and verifies
	Committed = "committed" // handed over
	Failed    = "failed"
	Cancelled = "cancelled"
)

// TokenPrefix starts every move token.
const TokenPrefix = "SYN-MOVE-"

// Kinds of Final.
const (
	KindDatabase = "database"
	KindGit      = "gitserver"
)

const (
	tokenLife = time.Hour // to start with it; the bound server keeps it
	stopLimit = 5 * time.Minute
	stopPoll  = 2 * time.Second
)

var (
	ErrOpen        = errors.New("a move is already open: cancel it first")
	ErrNotOpen     = errors.New("the move is not open any more")
	ErrNoMove      = errors.New("there is no move to cancel")
	ErrToken       = errors.New("the move token is not valid")
	ErrExpired     = errors.New("the move token has expired: start the move again")
	ErrOtherServer = errors.New("another server is already using this move token")
	ErrSwitched    = errors.New("the cluster has already switched to the new server")
	ErrFailedOver  = errors.New("a database failed over during the move: cancel it and start again")
)

// ChecksError says why a move cannot start.
type ChecksError struct{ Problems []string }

func (e *ChecksError) Error() string { return strings.Join(e.Problems, "; ") }

// Final is where moved data stopped. The new server must have all of it.
type Final struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
	// LSN: PostgreSQL's last write position. Snapshot: Valkey's last
	// snapshot. Dump: the Git server's last dump.
	LSN      string `json:"lsn,omitempty"`
	Snapshot string `json:"snapshot,omitempty"`
	Dump     string `json:"dump,omitempty"`
}

// Database is a database as a move sees it.
type Database struct {
	ID, Name, Engine, EnvironmentID, Health string
	Hosts                                   []string
	// Here: its primary is on this server. CanSwitch: a healthy replica
	// elsewhere can take over. Cache: it keeps nothing on disk.
	Here, CanSwitch, Cache bool
	// BackedUp: backups are set up, which is how its data moves.
	BackedUp bool
	Primary  int
}

// Service is a service as a move sees it.
type Service struct {
	ID, Name, EnvironmentID string
	Desired                 int
	Env                     []string
}

// Databases are the managed databases.
type Databases interface {
	MoveList(ctx context.Context) ([]Database, error)
	// SwitchAway makes a replica on another server the primary.
	SwitchAway(ctx context.Context, id string) error
	// Freeze stops a database taking writes and makes sure everything
	// written is in the recovery storage.
	Freeze(ctx context.Context, id string) (Final, error)
	StopMembers(ctx context.Context, id string) error
	// Release gives a frozen database back.
	Release(ctx context.Context, id string) error
	// Position is how far a database's writes got.
	Position(ctx context.Context, id string) (string, error)
}

// Apps are the services.
type Apps interface {
	Services(ctx context.Context) ([]Service, error)
	Running(ctx context.Context, id string) (int, error)
	Enqueue(id string)
}

// Git is the built-in Git server.
type Git interface {
	Enabled() bool
	// Dump copies the frozen server into the recovery storage.
	Dump(ctx context.Context) (string, error)
	// Changed applies that it was frozen or thawed.
	Changed()
}

// Cluster is the controller itself.
type Cluster interface {
	Facts(ctx context.Context) (Facts, error)
	// Backup writes a controller backup to the recovery storage.
	Backup(ctx context.Context) error
	// Retire runs once the cluster is handed over.
	Retire(ctx context.Context)
}

// Record is a move and how far it got.
type Record struct {
	ID        string    `json:"id,omitempty"`
	State     string    `json:"state,omitempty"`
	TokenHash string    `json:"tokenHash,omitempty"`
	CreatedAt time.Time `json:"createdAt,omitzero"`
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	// Receiver is the server the token is bound to; Address is where it is.
	Receiver string `json:"receiver,omitempty"`
	Address  string `json:"address,omitempty"`
	Step     string `json:"step,omitempty"`
	Problem  string `json:"problem,omitempty"`
	// What the new server reports about itself.
	NewStep    string `json:"newStep,omitempty"`
	NewProblem string `json:"newProblem,omitempty"`
	// Paused services, held databases and the frozen Git server.
	Paused    []string `json:"paused,omitempty"`
	Databases []string `json:"databases,omitempty"`
	GitFrozen bool     `json:"gitFrozen,omitempty"`
	Finals    []Final  `json:"finals,omitempty"`
	// Primaries are the databases' primaries when the backup was made.
	Primaries map[string]int `json:"primaries,omitempty"`
}

// View is a record without the token's hash.
type View = Record

// Open reports whether the move still goes on.
func (r Record) Open() bool {
	return r.State == Waiting || r.State == Copying || r.State == Preparing || r.State == Ready
}

// holding: writes are stopped and changes paused.
func (r Record) holding() bool {
	return r.State == Preparing || r.State == Ready || r.State == Committed
}

// Mover runs the move on the old controller.
type Mover struct {
	Databases Databases
	Apps      Apps
	Git       Git
	Cluster   Cluster
	// Uses reports whether a service uses a database.
	Uses func(Database, Service) bool

	st  *store.Store
	log *slog.Logger

	now            func() time.Time
	poll, stopWait time.Duration

	op sync.Mutex // one of start, prepare, commit, cancel at a time

	mu     sync.RWMutex
	s      Record
	cancel context.CancelFunc
	done   chan struct{}
	wg     sync.WaitGroup
}

// New reads the move kept in the store. Resume must run once the
// dependencies are set.
func New(ctx context.Context, st *store.Store, log *slog.Logger) (*Mover, error) {
	m := &Mover{st: st, log: log, now: time.Now, poll: stopPoll, stopWait: stopLimit}
	raw, ok, err := st.GetSetting(ctx, SettingState)
	if err != nil {
		return nil, err
	}
	if ok {
		if err := json.Unmarshal([]byte(raw), &m.s); err != nil {
			return nil, fmt.Errorf("the saved move is damaged: %w", err)
		}
	}
	return m, nil
}

func (m *Mover) record() Record {
	if m == nil {
		return Record{}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	r := m.s
	r.Paused, r.Databases, r.Finals = slices.Clone(r.Paused), slices.Clone(r.Databases), slices.Clone(r.Finals)
	return r
}

// update changes the record and saves it.
func (m *Mover) update(ctx context.Context, change func(*Record)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.s
	change(&next)
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := m.st.SetSetting(context.WithoutCancel(ctx), SettingState, string(b)); err != nil {
		return err
	}
	m.s = next
	return nil
}

// View is the move as it stands.
func (m *Mover) View() View {
	r := m.record()
	r.TokenHash = ""
	return r
}

// Held reports whether a kind of work waits for the move. Notifications go
// out throughout.
func (m *Mover) Held(kind string) bool { return m.record().holding() && kind != "notify" }

// DatabaseHeld: a frozen database is left as it is.
func (m *Mover) DatabaseHeld(id string) bool {
	r := m.record()
	return r.holding() && slices.Contains(r.Databases, id)
}

// ServicePaused: a service that uses moved data runs no tasks.
func (m *Mover) ServicePaused(id string) bool {
	r := m.record()
	return r.holding() && slices.Contains(r.Paused, id)
}

// ChangesBlocked reports whether changes are refused, and why.
func (m *Mover) ChangesBlocked() (string, bool) {
	r := m.record()
	switch {
	case r.State == Committed:
		return "this controller handed the cluster over to a new server", true
	case r.holding():
		return "the cluster is moving to a new server: changes are paused until it is done, or cancelled under Settings → Move to a new server", true
	}
	return "", false
}

// Retired reports whether the cluster was handed over.
func (m *Mover) Retired() bool { return m.record().State == Committed }

// GitFrozen reports whether the Git server takes no writes.
func (m *Mover) GitFrozen() bool {
	r := m.record()
	return r.holding() && r.GitFrozen
}

func newToken() string {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return TokenPrefix + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
}

func (m *Mover) report(ctx context.Context) (Report, error) {
	f, err := m.Cluster.Facts(ctx)
	if err != nil {
		return Report{}, err
	}
	return Evaluate(f), nil
}

// Check says what stands in the way of a move now.
func (m *Mover) Check(ctx context.Context) (Report, error) { return m.report(ctx) }

// Start opens a move and returns its token, which is not kept.
func (m *Mover) Start(ctx context.Context) (string, View, error) {
	m.op.Lock()
	defer m.op.Unlock()
	if r := m.record(); r.Open() || r.State == Committed {
		return "", View{}, ErrOpen
	}
	report, err := m.report(ctx)
	if err != nil {
		return "", View{}, err
	}
	if len(report.Problems) > 0 {
		return "", View{}, &ChecksError{report.Problems}
	}
	token := newToken()
	now := m.now().UTC().Truncate(time.Second)
	err = m.update(ctx, func(r *Record) {
		*r = Record{ID: auth.NewID("mov_"), State: Waiting, TokenHash: auth.HashToken(token), CreatedAt: now, ExpiresAt: now.Add(tokenLife)}
	})
	if err != nil {
		return "", View{}, err
	}
	return token, m.View(), nil
}

// allowed reports whether a server may use the move's token now.
func (m *Mover) allowed(r Record, receiver string) error {
	switch {
	case r.Receiver != "" && r.Receiver != receiver:
		return ErrOtherServer
	case r.State == Waiting && m.now().After(r.ExpiresAt):
		return ErrExpired
	}
	return nil
}

// Authorize checks a new server's token. It also answers for a move that has
// ended, so that the server hears of it.
func (m *Mover) Authorize(token, receiver string) (View, error) {
	r := m.record()
	if receiver == "" || r.TokenHash == "" || !auth.TokenMatches(token, r.TokenHash) {
		return View{}, ErrToken
	}
	if err := m.allowed(r, receiver); err != nil {
		return View{}, err
	}
	r.TokenHash = ""
	return r, nil
}

// Copy binds the move to the new server, which copies the databases from the
// recovery storage before it asks for anything to stop.
func (m *Mover) Copy(ctx context.Context, receiver, address string) error {
	m.op.Lock()
	defer m.op.Unlock()
	r := m.record()
	if err := m.allowed(r, receiver); err != nil {
		return err
	}
	switch r.State {
	case Copying:
		return nil // asked again
	case Waiting:
	default:
		return ErrNotOpen
	}
	return m.update(ctx, func(r *Record) {
		r.State, r.Receiver, r.Address, r.Step = Copying, receiver, address, "the new server is copying the databases"
	})
}

// Positions are how far the writes of each database got that moves by way of
// the storage: what the new server's copies have to reach.
func (m *Mover) Positions(ctx context.Context) (map[string]string, error) {
	list, err := m.Databases.MoveList(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, d := range list {
		if d.Engine != "postgres" || !d.Here || d.CanSwitch || d.Cache || !d.BackedUp {
			continue
		}
		at, err := m.Databases.Position(ctx, d.ID)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.Name, err)
		}
		out[d.ID] = at
	}
	return out, nil
}

// Prepare binds the move to the new server and starts stopping writes; the
// steps run in the background. A server that copied ahead is told what stands
// in the way and asks again, rather than losing its copies.
func (m *Mover) Prepare(ctx context.Context, receiver, address string) error {
	m.op.Lock()
	defer m.op.Unlock()
	r := m.record()
	if err := m.allowed(r, receiver); err != nil {
		return err
	}
	switch r.State {
	case Preparing, Ready:
		return nil // asked again
	case Waiting:
	case Copying:
		report, err := m.report(ctx)
		if err != nil {
			return err
		}
		if len(report.Problems) > 0 {
			return &ChecksError{report.Problems}
		}
	default:
		return ErrNotOpen
	}
	err := m.update(ctx, func(r *Record) {
		r.State, r.Receiver, r.Address, r.Step = Preparing, receiver, address, "checking the cluster"
	})
	if err != nil {
		return err
	}
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	m.mu.Lock()
	m.cancel, m.done = cancel, done
	m.mu.Unlock()
	go func() {
		defer close(done)
		defer cancel()
		err := m.prepare(run)
		if err == nil || run.Err() != nil {
			return // a cancel gives everything back itself
		}
		m.log.Error("the move could not be prepared; carrying on here", "err", err)
		m.release(context.WithoutCancel(run), Failed, err.Error())
	}()
	return nil
}

func (m *Mover) step(ctx context.Context, step string, change func(*Record)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.update(ctx, func(r *Record) {
		r.Step = step
		if change != nil {
			change(r)
		}
	})
}

// prepare stops writes in an order that loses nothing: first the databases
// that can carry on elsewhere, then the services that write, then the data
// itself, and the controller's backup last.
func (m *Mover) prepare(ctx context.Context) error {
	report, err := m.report(ctx)
	if err != nil {
		return err
	}
	if len(report.Problems) > 0 {
		return &ChecksError{report.Problems}
	}
	list, err := m.Databases.MoveList(ctx)
	if err != nil {
		return err
	}
	for _, d := range list {
		if !d.Here || !d.CanSwitch {
			continue
		}
		if err := m.step(ctx, "switching "+d.Name+" to another server", nil); err != nil {
			return err
		}
		if err := m.Databases.SwitchAway(ctx, d.ID); err != nil {
			return fmt.Errorf("switch %s to another server: %w", d.Name, err)
		}
	}
	if list, err = m.Databases.MoveList(ctx); err != nil {
		return err
	}
	var moved []Database
	for _, d := range list {
		if d.Here && !d.Cache {
			moved = append(moved, d)
		}
	}
	if err := m.pause(ctx, moved); err != nil {
		return err
	}
	var finals []Final
	for _, d := range moved {
		err := m.step(ctx, "stopping writes to "+d.Name, func(r *Record) { r.Databases = append(slices.Clone(r.Databases), d.ID) })
		if err != nil {
			return err
		}
		f, err := m.Databases.Freeze(ctx, d.ID)
		if err != nil {
			return fmt.Errorf("stop writes to %s: %w", d.Name, err)
		}
		if err := m.Databases.StopMembers(ctx, d.ID); err != nil {
			return fmt.Errorf("stop %s: %w", d.Name, err)
		}
		finals = append(finals, f)
	}
	if m.Git.Enabled() {
		if err := m.step(ctx, "copying the Git server", func(r *Record) { r.GitFrozen = true }); err != nil {
			return err
		}
		m.Git.Changed()
		dump, err := m.Git.Dump(ctx)
		if err != nil {
			return fmt.Errorf("copy the Git server: %w", err)
		}
		finals = append(finals, Final{Kind: KindGit, ID: KindGit, Name: "Git server", Dump: dump})
	}
	if list, err = m.Databases.MoveList(ctx); err != nil {
		return err
	}
	primaries := map[string]int{}
	for _, d := range list {
		primaries[d.ID] = d.Primary
	}
	err = m.step(ctx, "backing up the controller", func(r *Record) { r.Finals, r.Primaries = finals, primaries })
	if err != nil {
		return err
	}
	if err := m.Cluster.Backup(ctx); err != nil {
		return fmt.Errorf("back up the controller: %w", err)
	}
	return m.step(ctx, "waiting for the new server to restore and verify", func(r *Record) { r.State = Ready })
}

// pause stops the services that use what moves and waits until none runs.
func (m *Mover) pause(ctx context.Context, moved []Database) error {
	services, err := m.Apps.Services(ctx)
	if err != nil {
		return err
	}
	var pause []Service
	for _, sv := range services {
		if sv.Desired > 0 && slices.ContainsFunc(moved, func(d Database) bool { return m.Uses(d, sv) }) {
			pause = append(pause, sv)
		}
	}
	if len(pause) == 0 {
		return nil
	}
	err = m.step(ctx, "stopping the services that use the databases", func(r *Record) {
		r.Paused = nil
		for _, sv := range pause {
			r.Paused = append(r.Paused, sv.ID)
		}
	})
	if err != nil {
		return err
	}
	for _, sv := range pause {
		m.Apps.Enqueue(sv.ID)
	}
	deadline := time.After(m.stopWait)
	for {
		var running []string
		for _, sv := range pause {
			n, err := m.Apps.Running(ctx, sv.ID)
			if err != nil {
				return err
			}
			if n > 0 {
				running = append(running, sv.Name)
			}
		}
		if len(running) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return fmt.Errorf("these services did not stop: %s", strings.Join(running, ", "))
		case <-time.After(m.poll):
		}
	}
}

// release ends a move and gives back everything it held.
func (m *Mover) release(ctx context.Context, state, problem string) {
	was := m.record()
	err := m.update(ctx, func(r *Record) {
		r.State, r.Problem, r.Step = state, problem, ""
		r.Paused, r.Databases, r.GitFrozen, r.Finals, r.Primaries = nil, nil, false, nil, nil
	})
	if err != nil {
		m.log.Error("save the end of the move", "err", err)
		return
	}
	for _, id := range was.Databases {
		if err := m.Databases.Release(ctx, id); err != nil {
			m.log.Warn("give a database back after the move", "database", id, "err", err)
		}
	}
	for _, id := range was.Paused {
		m.Apps.Enqueue(id)
	}
	if was.GitFrozen {
		m.Git.Changed()
	}
}

// Resume deals with a move the controller was stopped in the middle of.
func (m *Mover) Resume(ctx context.Context) {
	m.op.Lock()
	defer m.op.Unlock()
	if m.record().State == Preparing {
		m.release(ctx, Failed, "the controller restarted during the preparation: start the move again")
	}
}

// Commit hands the cluster over to the new server, which has verified it.
func (m *Mover) Commit(ctx context.Context, receiver string) error {
	m.op.Lock()
	defer m.op.Unlock()
	r := m.record()
	if r.Receiver != "" && r.Receiver != receiver {
		return ErrOtherServer
	}
	switch r.State {
	case Committed:
		return nil
	case Ready:
	default:
		return ErrNotOpen
	}
	list, err := m.Databases.MoveList(ctx)
	if err != nil {
		return err
	}
	for _, d := range list {
		// The new server's records are from the backup: a primary changed
		// since would not be the one it brings back.
		if was, ok := r.Primaries[d.ID]; ok && was != d.Primary && !slices.Contains(r.Databases, d.ID) {
			return fmt.Errorf("%w (%s)", ErrFailedOver, d.Name)
		}
	}
	if err := m.update(ctx, func(r *Record) { r.State, r.Step = Committed, "handed over to the new server" }); err != nil {
		return err
	}
	m.log.Warn("the cluster was handed over to a new server; this controller is retired", "address", r.Address)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.Cluster.Retire(context.WithoutCancel(ctx))
	}()
	return nil
}

// Report keeps what the new server says about its work, for the person.
func (m *Mover) Report(ctx context.Context, receiver, step, problem string) error {
	m.op.Lock()
	defer m.op.Unlock()
	r := m.record()
	if r.Receiver != receiver {
		return ErrOtherServer
	}
	if r.State != Copying && r.State != Preparing && r.State != Ready && r.State != Committed {
		return ErrNotOpen
	}
	return m.update(ctx, func(r *Record) { r.NewStep, r.NewProblem = step, problem })
}

// Cancel ends the move and the cluster carries on here.
func (m *Mover) Cancel(ctx context.Context) error {
	m.op.Lock()
	defer m.op.Unlock()
	switch m.record().State {
	case "":
		return ErrNoMove
	case Committed:
		return ErrSwitched
	case Cancelled, Failed:
		return nil
	}
	m.mu.RLock()
	cancel, done := m.cancel, m.done
	m.mu.RUnlock()
	if cancel != nil {
		cancel()
		<-done
	}
	m.release(ctx, Cancelled, "")
	return nil
}

// Wait returns when no background work of the move runs.
func (m *Mover) Wait() {
	m.mu.RLock()
	done := m.done
	m.mu.RUnlock()
	if done != nil {
		<-done
	}
	m.wg.Wait()
}
