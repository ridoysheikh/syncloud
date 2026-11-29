package recovery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/dbs"
)

// The runner brings a cluster back in order: it takes ownership of the
// storage, tells the workers the new address, waits for the platform and then
// recovers each item, releasing it from the gate when its turn comes. An item
// counts only once it is backed up again. Progress is saved at every step, so
// a restart carries on.

// Phases. Databases, files, images and services overlap: the phase shown is
// the first of them still open.
const (
	PhaseClaim     = "claim"
	PhaseAddress   = "address"
	PhasePlatform  = "platform"
	PhaseDatabases = "databases"
	PhaseFiles     = "files"
	PhaseImages    = "images"
	PhaseServices  = "services"
	PhaseDNS       = "dns"
	PhaseDone      = "done"
)

// More item kinds (see gate.go).
const KindImage = "image"

const (
	retryEvery   = 5 * time.Minute // the first retries
	retryQuick   = 5
	retryLater   = time.Hour
	backupEvery  = 2 * time.Minute // between tries of the first new backup
	imageTimeout = time.Hour
	serveTimeout = 30 * time.Minute
	dnsEvery     = time.Minute
	dnsTries     = 5
	moveLook     = 10 * time.Second // how often a move's old controller is asked
	// followWait is how long a service waits for the servers that run it to
	// find this controller (an agent looks for a moved one a few times a minute).
	followWait = 3 * time.Minute
	// actionRestore: the item's data is being brought back from the storage.
	actionRestore  = "restore"
	actionRestored = "restored"
)

// Databases are the managed databases.
type Databases interface {
	RecoveryList(ctx context.Context) ([]dbs.RecoveryDatabase, error)
	PlanRecovery(ctx context.Context, id string, nodes dbs.NodeReport) (dbs.Plan, error)
	UseSurvivor(ctx context.Context, id string, ordinal int) error
	StartRebuild(ctx context.Context, id string, since time.Time, target *time.Time) error
	KeepData(ctx context.Context, id string) error
	RebuildValkey(ctx context.Context, id string, since time.Time) error
	Rebuilt(ctx context.Context, id string, since time.Time) (healthy, backedUp bool, recoveredTo *time.Time, err error)
	BackupNow(ctx context.Context, id string) error
	ResetLostEtcd(ctx context.Context, nodes dbs.NodeReport, since time.Time) (bool, error)
	Reached(ctx context.Context, id string, p dbs.Position) error
	AdoptCopy(ctx context.Context, id string, since time.Time, lsn string) error
}

// Service is a service as the recovery sees it.
type Service struct {
	ID, Name, EnvironmentID string
	Desired                 int
	// Env are the plain values of its variables (to find database names).
	Env []string
	// Nodes run its tasks.
	Nodes []Node
}

// Node is a server.
type Node struct{ ID, Name string }

// Apps are the services.
type Apps interface {
	Services(ctx context.Context) ([]Service, error)
	Serving(ctx context.Context, id string) bool
	Enqueue(id string)
}

// Images are the images services run.
type Images interface {
	// Present reports whether a service's image can be pulled.
	Present(ctx context.Context, serviceID string) (bool, error)
	// Rebuild builds it again; false when it was not built here.
	Rebuild(ctx context.Context, serviceID string) (bool, error)
}

// Git is the built-in Git server.
type Git interface {
	Enabled() bool
	Answers() bool
	// RestoreDump loads a dump, the newest when name is "".
	RestoreDump(ctx context.Context, name string) error
	Dump(ctx context.Context) error
}

// DNS repoints the provider records that held the old address.
type DNS interface {
	Repoint(ctx context.Context, from, to string) (changed, manual []string, err error)
}

// Platform is what everything else needs first.
type Platform interface {
	// Claim returns nil once this controller owns the recovery storage.
	Claim(ctx context.Context) error
	// Publish tells the workers where the controller is now.
	Publish(ctx context.Context) error
	// Ready returns nil once the platform's own parts answer.
	Ready(ctx context.Context) error
}

// Switch is the old controller of a planned move, as this one sees it.
type Switch interface {
	// Status is the move's state there.
	Status(ctx context.Context) (string, error)
	// Commit has the old controller hand the cluster over.
	Commit(ctx context.Context) error
	// TakeOver lets this controller claim the recovery storage.
	TakeOver() error
	Report(ctx context.Context, step, problem string) error
}

// Runner runs a recovery.
type Runner struct {
	Gate      *Gate
	Platform  Platform
	Databases Databases
	Apps      Apps
	Images    Images
	Git       Git
	DNS       DNS
	// Nodes reports the connected nodes and their volumes.
	Nodes func(ctx context.Context) dbs.NodeReport
	// NodeWait is how long a node that may hold data is waited for.
	NodeWait time.Duration
	// Finished runs once when everything is back.
	Finished func(ctx context.Context)
	// Switch is set for a planned move; Switched runs once the cluster is
	// this controller's.
	Switch   Switch
	Switched func(ctx context.Context)
	Log      *slog.Logger

	now   func() time.Time
	spawn func(func())

	mu     sync.Mutex // one step or retry at a time
	looked time.Time  // when the old controller of a move was last asked

	gitMu      sync.Mutex
	gitRunning bool
	gitDone    bool
	gitErr     error
}

func (r *Runner) clock() time.Time {
	if r.now != nil {
		return r.now().UTC()
	}
	return time.Now().UTC()
}

// Run steps the recovery until it is finished or ctx ends.
func (r *Runner) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for r.Gate.Active() {
		r.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// View is the recovery's progress.
func (r *Runner) View() State { return r.Gate.State() }

func (r *Runner) update(ctx context.Context, change func(*State)) {
	if err := r.Gate.Update(ctx, change); err != nil {
		r.Log.Error("save the recovery's progress", "err", err)
	}
}

// set saves one item.
func (r *Runner) set(ctx context.Context, it Item) {
	r.update(ctx, func(s *State) {
		for i := range s.Items {
			if s.Items[i].Kind == it.Kind && s.Items[i].ID == it.ID {
				s.Items[i] = it
				return
			}
		}
		s.Items = append(s.Items, it)
	})
}

func (r *Runner) problem(ctx context.Context, err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if r.Gate.State().Problem != msg {
		r.update(ctx, func(s *State) { s.Problem = msg })
		if msg != "" {
			r.Log.Warn("recovery", "problem", msg)
		}
	}
}

// Tick makes whatever progress can be made now.
func (r *Runner) Tick(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.Gate.State()
	if !s.Active || s.FinishedAt != nil {
		return
	}
	if s.Move != nil && (s.Move.Cancelled || (s.verifying() && !r.watchMove(ctx, s))) {
		return
	}
	if s.Drill && (s.Phase == PhaseClaim || s.Phase == PhaseAddress) {
		r.update(ctx, func(s *State) { s.Phase = PhasePlatform })
	}
	s = r.Gate.State()
	if s.Phase == PhaseClaim {
		if err := r.Platform.Claim(ctx); err != nil {
			r.problem(ctx, fmt.Errorf("take over the recovery storage: %w", err))
			return
		}
		r.update(ctx, func(s *State) { s.Phase, s.Problem = PhaseAddress, "" })
	}
	if s = r.Gate.State(); s.Phase == PhaseAddress {
		if err := r.Platform.Publish(ctx); err != nil {
			r.problem(ctx, fmt.Errorf("publish the new address: %w", err))
			return
		}
		at := r.clock()
		r.update(ctx, func(s *State) { s.Phase, s.AddressedAt, s.Problem = PhasePlatform, at, "" })
	}
	if s = r.Gate.State(); s.Phase == PhasePlatform {
		if s.AddressedAt.IsZero() { // a drill
			at := r.clock()
			r.update(ctx, func(s *State) { s.AddressedAt = at })
		}
		if err := r.Platform.Ready(ctx); err != nil {
			// An etcd on servers that are gone would be waited for for ever.
			if _, rerr := r.Databases.ResetLostEtcd(ctx, r.nodes(ctx), s.StartedAt); rerr != nil {
				r.Log.Warn("replace the lost etcd", "err", rerr)
			}
			r.problem(ctx, err)
			return
		}
		items, err := r.items(ctx, s)
		if err != nil {
			r.problem(ctx, err)
			return
		}
		r.update(ctx, func(s *State) { s.Phase, s.Items, s.Problem = PhaseDatabases, items, "" })
	}
	r.dns(ctx)
	r.databases(ctx)
	r.files(ctx)
	r.images(ctx)
	r.services(ctx)
	r.finish(ctx)
}

// nodes is what the nodes say, with those not connected counted as gone once
// they have been waited for. A drill takes no workers: they are gone at once.
func (r *Runner) nodes(ctx context.Context) dbs.NodeReport {
	s := r.Gate.State()
	nodes := r.Nodes(ctx)
	// A move never gives up on a server: what is on it was not copied.
	if s.Drill || (s.Move == nil && !s.AddressedAt.IsZero() && r.clock().Sub(s.AddressedAt) >= r.NodeWait) {
		gone := map[string]bool{}
		for _, n := range nodes.All {
			if !nodes.Connected[n] {
				gone[n] = true
			}
		}
		nodes.Gone = gone
	}
	return nodes
}

// items lists what there is to recover.
func (r *Runner) items(ctx context.Context, s State) ([]Item, error) {
	drill := s.Drill
	var out []Item
	list, err := r.Databases.RecoveryList(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the databases: %w", err)
	}
	if s.verifying() {
		return r.movedItems(s, list)
	}
	for _, d := range list {
		out = append(out, Item{Kind: KindDatabase, ID: d.ID, Name: d.Name, State: ItemWaiting})
	}
	if r.Git.Enabled() {
		it := Item{Kind: KindGitServer, ID: KindGitServer, Name: "Git server", State: ItemWaiting}
		if _, ok := s.final(KindGitServer); ok {
			// Copied and verified before the switch: only its new dump is due.
			it.State, it.Action, it.Detail = ItemRecovering, actionRestored, "copied from the old server"
		}
		out = append(out, it)
	}
	services, err := r.Apps.Services(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the services: %w", err)
	}
	var images []Item
	for _, sv := range services {
		it := Item{Kind: KindService, ID: sv.ID, Name: sv.Name, State: ItemWaiting}
		if sv.Desired == 0 {
			it.State, it.Detail = ItemDone, "stopped on purpose"
		} else if !drill {
			present, err := r.Images.Present(ctx, sv.ID)
			if err != nil {
				return nil, fmt.Errorf("look for the image of %s: %w", sv.Name, err)
			}
			if !present {
				images = append(images, Item{Kind: KindImage, ID: sv.ID, Name: sv.Name, State: ItemWaiting})
			}
		}
		out = append(out, it)
	}
	return append(out, images...), nil
}

func (r *Runner) dns(ctx context.Context) {
	s := r.Gate.State()
	if s.verifying() || s.DNSDone || (s.DNSRetryAt != nil && r.clock().Before(*s.DNSRetryAt)) {
		return
	}
	var changed, manual []string
	switch {
	case s.OldIP == "" || s.OldIP == s.NewIP:
	case s.Drill:
		manual = []string{fmt.Sprintf("a recovery would move DNS records from %s to %s", s.OldIP, s.NewIP)}
	default:
		var err error
		if changed, manual, err = r.DNS.Repoint(ctx, s.OldIP, s.NewIP); err != nil {
			err = fmt.Errorf("move the DNS records to %s: %w", s.NewIP, err)
			if s.DNSTries+1 < dnsTries {
				at := r.clock().Add(dnsEvery)
				r.problem(ctx, err)
				r.update(ctx, func(s *State) { s.DNSTries, s.DNSRetryAt = s.DNSTries+1, &at })
				return
			}
			// A provider that keeps failing does not hold the recovery open.
			manual = append(manual, fmt.Sprintf("change the DNS records that point at %s to %s yourself: SynCloud could not (%v)", s.OldIP, s.NewIP, err))
		}
		r.problem(ctx, nil)
	}
	r.update(ctx, func(s *State) { s.DNSDone, s.DNSChanged, s.Manual = true, changed, manual })
}

func (r *Runner) kind(kind string) []Item {
	var out []Item
	for _, it := range r.Gate.State().Items {
		if it.Kind == kind {
			out = append(out, it)
		}
	}
	return out
}

// fail marks an item and sets when it is tried again. One with nothing to be
// restored from is lost: it is reported and holds nothing back.
func (r *Runner) fail(ctx context.Context, it Item, err error) {
	if errors.Is(err, backup.ErrNothingToRestore) {
		it.State, it.Detail, it.RetryAt = ItemLost, "lost: "+err.Error(), nil
		r.Log.Error("recovery: an item cannot be brought back", "kind", it.Kind, "name", it.Name, "err", err)
		r.set(ctx, it)
		return
	}
	it.State, it.Detail = ItemFailed, err.Error()
	it.Attempts++
	wait := retryEvery
	if it.Attempts >= retryQuick {
		wait = retryLater
	}
	at := r.clock().Add(wait)
	it.RetryAt = &at
	r.Log.Warn("recovery of an item failed", "kind", it.Kind, "name", it.Name, "attempt", it.Attempts, "err", err)
	r.set(ctx, it)
}

// due reports whether a failed item's next try has come, readying it.
func (r *Runner) due(it *Item) bool {
	if it.State != ItemFailed || it.RetryAt == nil || r.clock().Before(*it.RetryAt) {
		return false
	}
	it.State, it.RetryAt = ItemWaiting, nil
	return true
}

func (r *Runner) databases(ctx context.Context) {
	items := r.kind(KindDatabase)
	if len(items) == 0 {
		return
	}
	list, err := r.Databases.RecoveryList(ctx)
	if err != nil {
		r.problem(ctx, fmt.Errorf("list the databases: %w", err))
		return
	}
	for _, it := range items {
		i := slices.IndexFunc(list, func(d dbs.RecoveryDatabase) bool { return d.ID == it.ID })
		if i < 0 {
			if it.State != ItemDone && it.State != ItemLost {
				it.State, it.Detail = ItemDone, "deleted during the recovery"
				r.set(ctx, it)
			}
			continue
		}
		if r.due(&it) {
			r.set(ctx, it)
		}
		switch it.State {
		case ItemWaiting:
			r.startDatabase(ctx, it, list[i])
		case ItemRecovering, ItemVerifying:
			r.followDatabase(ctx, it, list[i])
		}
	}
}

func (r *Runner) startDatabase(ctx context.Context, it Item, d dbs.RecoveryDatabase) {
	s := r.Gate.State()
	restore := func() error {
		if d.Engine == dbs.EnginePostgres {
			return r.Databases.StartRebuild(ctx, it.ID, s.StartedAt, it.TargetTime)
		}
		return r.Databases.RebuildValkey(ctx, it.ID, s.StartedAt)
	}
	if lsn := s.copied(it.ID); lsn != "" && s.verifying() {
		// Copied here while the old cluster still ran: taken over as it is,
		// and shown to be whole like a restored one.
		if err := r.Databases.AdoptCopy(ctx, it.ID, s.StartedAt, lsn); err != nil {
			r.fail(ctx, it, err)
			return
		}
		it.State, it.Detail = ItemRecovering, "taking over the copy made before the switch"
		r.set(ctx, it)
		return
	}
	if _, moved := s.final(it.ID); moved && !s.Drill && it.Action != actionRestore {
		// Its data is on this server, copied and verified before the switch.
		if err := r.Databases.KeepData(ctx, it.ID); err != nil {
			r.fail(ctx, it, err)
			return
		}
		it.State, it.Detail = ItemRecovering, "kept the data copied from the old server"
		r.set(ctx, it)
		return
	}
	// Once its data is being brought back, it stays that way: a half
	// restored volume is not a survivor.
	if it.Action != actionRestore {
		plan, err := r.Databases.PlanRecovery(ctx, it.ID, r.nodes(ctx))
		if err != nil {
			r.fail(ctx, it, err)
			return
		}
		switch plan.Action {
		case dbs.ActionWait:
			detail := "waiting for " + strings.Join(plan.Waiting, ", ") + ", which may have its data"
			if it.Detail != detail {
				it.Detail = detail
				r.set(ctx, it)
			}
			return
		case dbs.ActionFailover:
			if err := r.Databases.UseSurvivor(ctx, it.ID, plan.Primary); err != nil {
				r.fail(ctx, it, err)
				return
			}
			it.Detail = "kept its data on a server that survived"
		case dbs.ActionNone:
			if err := r.Databases.KeepData(ctx, it.ID); err != nil {
				r.fail(ctx, it, err)
				return
			}
			it.Detail = "kept its data on a server that survived"
		default:
			it.Action = actionRestore
		}
		it.Note = ""
		if len(plan.Absent) > 0 {
			it.Note = strings.Join(plan.Absent, ", ") + " did not return and may hold newer data, which is left as it is"
		}
	}
	if it.Action == actionRestore {
		if err := restore(); err != nil {
			r.fail(ctx, it, err)
			return
		}
		it.Detail = "restoring from the recovery storage"
	}
	it.State = ItemRecovering
	r.set(ctx, it)
}

func (r *Runner) followDatabase(ctx context.Context, it Item, d dbs.RecoveryDatabase) {
	s := r.Gate.State()
	healthy, backedUp, to, err := r.Databases.Rebuilt(ctx, it.ID, s.StartedAt)
	if err != nil {
		r.fail(ctx, it, err)
		return
	}
	if to != nil {
		it.RecoveredTo = to
	}
	if it.State == ItemRecovering {
		if !healthy {
			return
		}
		it.State, it.Detail, it.RetryAt = ItemVerifying, "waiting for its first new backup", nil
	}
	switch {
	case s.verifying():
		if !healthy {
			return
		}
		f, _ := s.final(it.ID)
		if err := r.Databases.Reached(ctx, it.ID, dbs.Position{LSN: f.LSN, Snapshot: f.Snapshot}); err != nil {
			r.fail(ctx, it, err)
			return
		}
		it.State, it.Detail, it.RetryAt = ItemDone, "copied: it has everything the old server had", nil
	case s.Drill:
		if !healthy {
			return
		}
		it.State, it.Detail = ItemDone, withNote("restored", it)
	case !d.BackedUp:
		it.State, it.Detail = ItemDone, withNote("recovered; no backups are set up for it", it)
	case backedUp:
		it.State, it.Detail, it.RetryAt = ItemDone, withNote("recovered and backed up again", it), nil
	case it.RetryAt == nil || !r.clock().Before(*it.RetryAt):
		r.set(ctx, it) // verifying releases its backups before one starts
		next := r.clock().Add(backupEvery)
		it.RetryAt = &next
		if err := r.Databases.BackupNow(ctx, it.ID); err != nil {
			it.Detail = "waiting for its first new backup: " + err.Error()
		}
	}
	r.set(ctx, it)
}

// withNote adds what the person should know to an item's outcome.
func withNote(outcome string, it Item) string {
	if it.Note != "" {
		return outcome + "; " + it.Note
	}
	return outcome
}

func (r *Runner) files(ctx context.Context) {
	for _, it := range r.kind(KindGitServer) {
		s := r.Gate.State()
		drill := s.Drill
		dump := "" // the newest, except the one a move's old server made last
		if f, ok := s.final(KindGitServer); ok && s.verifying() {
			dump = f.Dump
		}
		restore := func(ctx context.Context) error { return r.Git.RestoreDump(ctx, dump) }
		if r.due(&it) {
			r.set(ctx, it)
		}
		r.gitMu.Lock()
		running, done, result := r.gitRunning, r.gitDone, r.gitErr
		if done {
			r.gitRunning, r.gitDone, r.gitErr = false, false, nil
			running = false
		}
		r.gitMu.Unlock()
		start := func(f func(context.Context) error) {
			r.gitMu.Lock()
			r.gitRunning = true
			r.gitMu.Unlock()
			spawn := r.spawn
			if spawn == nil {
				spawn = func(f func()) { go f() }
			}
			spawn(func() {
				err := f(context.WithoutCancel(ctx))
				r.gitMu.Lock()
				r.gitDone, r.gitErr = true, err
				r.gitMu.Unlock()
			})
		}
		switch {
		case it.State == ItemWaiting && !running && r.Git.Answers():
			it.State, it.Action, it.Detail = ItemRecovering, "", "loading the newest dump"
			r.set(ctx, it)
			start(restore)
		case it.State == ItemRecovering && done:
			if result != nil {
				r.fail(ctx, it, result)
				continue
			}
			it.Action = actionRestored
			r.set(ctx, it)
		case it.State == ItemRecovering && !running && it.Action != actionRestored:
			start(restore) // the controller restarted while it ran
		case it.State == ItemRecovering && it.Action == actionRestored && r.Git.Answers():
			if drill {
				it.State, it.Detail = ItemDone, "restored"
				r.set(ctx, it)
				continue
			}
			it.State, it.Detail = ItemVerifying, "waiting for its first new dump"
			r.set(ctx, it)
			start(r.Git.Dump)
		case it.State == ItemVerifying && done:
			if result == nil {
				it.State, it.Detail, it.RetryAt = ItemDone, "recovered and backed up again", nil
			} else {
				at := r.clock().Add(backupEvery)
				it.RetryAt, it.Detail = &at, "waiting for its first new dump: "+result.Error()
			}
			r.set(ctx, it)
		case it.State == ItemVerifying && !running && r.Git.Answers() && (it.RetryAt == nil || !r.clock().Before(*it.RetryAt)):
			it.RetryAt = nil
			r.set(ctx, it)
			start(r.Git.Dump)
		}
	}
}

func (r *Runner) images(ctx context.Context) {
	for _, it := range r.kind(KindImage) {
		present := func() bool {
			ok, err := r.Images.Present(ctx, it.ID)
			return err == nil && ok
		}
		switch it.State {
		case ItemWaiting:
			started, err := r.Images.Rebuild(ctx, it.ID)
			switch {
			case err != nil:
				r.fail(ctx, it, fmt.Errorf("build the image again: %w", err))
				continue
			case !started:
				r.fail(ctx, it, errors.New("the image is missing from the registry and was not built here: push it again"))
				continue
			}
			since := r.clock()
			it.State, it.Detail, it.Since = ItemRecovering, "building it again", &since
			r.set(ctx, it)
		case ItemRecovering:
			if present() {
				it.State, it.Detail = ItemDone, "built again"
				r.set(ctx, it)
			} else if it.Since != nil && r.clock().Sub(*it.Since) > imageTimeout {
				r.fail(ctx, it, errors.New("the build did not bring the image back: see the service's builds"))
			}
		case ItemFailed:
			if present() {
				it.State, it.Detail, it.RetryAt = ItemDone, "back in the registry", nil
				r.set(ctx, it)
			} else if r.due(&it) {
				r.set(ctx, it)
			}
		}
	}
}

func (r *Runner) services(ctx context.Context) {
	items := r.kind(KindService)
	if len(items) == 0 {
		return
	}
	s := r.Gate.State()
	services, err := r.Apps.Services(ctx)
	if err != nil {
		r.problem(ctx, fmt.Errorf("list the services: %w", err))
		return
	}
	databases, err := r.Databases.RecoveryList(ctx)
	if err != nil {
		r.problem(ctx, fmt.Errorf("list the databases: %w", err))
		return
	}
	for _, it := range items {
		if it.State == ItemDone {
			continue
		}
		i := slices.IndexFunc(services, func(x Service) bool { return x.ID == it.ID })
		if i < 0 {
			it.State, it.Detail = ItemDone, "deleted during the recovery"
			r.set(ctx, it)
			continue
		}
		sv := services[i]
		if s.Drill {
			if ok, err := r.Images.Present(ctx, sv.ID); err == nil && ok {
				it.State, it.Detail = ItemDone, "its image can be pulled (a drill starts no services)"
				r.set(ctx, it)
			} else if it.State != ItemFailed {
				it.State, it.Detail = ItemFailed, "its image cannot be pulled"
				r.set(ctx, it)
			}
			continue
		}
		if it.State == ItemRecovering {
			switch {
			case r.Apps.Serving(ctx, sv.ID):
				it.State, it.Detail = ItemDone, "serving"
			case it.Since != nil && r.clock().Sub(*it.Since) > serveTimeout:
				it.State, it.Detail = ItemDone, "started, but it is not serving yet: see the service"
			default:
				continue
			}
			r.set(ctx, it)
			continue
		}
		why := r.waitsFor(sv, databases)
		if away := r.away(ctx, sv); why == "" && away != "" {
			why = away + ", which runs it"
		}
		if why != "" {
			if it.Detail != "waiting for "+why {
				it.Detail = "waiting for " + why
				r.set(ctx, it)
			}
			continue
		}
		since := r.clock()
		it.State, it.Detail, it.Since = ItemRecovering, "starting", &since
		r.set(ctx, it)
		r.Apps.Enqueue(sv.ID)
	}
}

// waitsFor names what a service still waits for: the databases of its
// environment and those its variables name, and its image.
func (r *Runner) waitsFor(sv Service, databases []dbs.RecoveryDatabase) string {
	s := r.Gate.State()
	state := func(kind, id string) (Item, bool) {
		for _, it := range s.Items {
			if it.Kind == kind && it.ID == id {
				return it, true
			}
		}
		return Item{}, false
	}
	var waits []string
	for _, d := range databases {
		if !dbs.UsedBy(d, sv.EnvironmentID, sv.Env) {
			continue
		}
		if it, ok := state(KindDatabase, d.ID); ok && it.State != ItemVerifying && it.State != ItemDone && it.State != ItemLost {
			waits = append(waits, d.Name)
		}
	}
	if it, ok := state(KindImage, sv.ID); ok && (it.State == ItemWaiting || it.State == ItemRecovering) {
		waits = append(waits, "its image")
	}
	return strings.Join(waits, ", ")
}

// away names the servers that run a service and have not found this
// controller yet. They are waited for from the moment the address was
// published: a service started sooner would have its containers replaced.
func (r *Runner) away(ctx context.Context, sv Service) string {
	if r.clock().Sub(r.Gate.State().AddressedAt) >= min(followWait, r.NodeWait) {
		return ""
	}
	connected := r.Nodes(ctx).Connected
	var away []string
	for _, n := range sv.Nodes {
		if !connected[n.ID] && !slices.Contains(away, n.Name) {
			away = append(away, n.Name)
		}
	}
	return strings.Join(away, ", ")
}

// finish ends the recovery once everything is back. An image only a person
// can bring back does not keep it open. A drill ends when every item is
// decided, and keeps its holds.
func (r *Runner) finish(ctx context.Context) {
	s := r.Gate.State()
	open := ""
	for _, kind := range []string{KindDatabase, KindGitServer, KindImage, KindService} {
		for _, it := range s.Items {
			closed := it.State == ItemDone || it.State == ItemLost || (it.State == ItemFailed && (kind == KindImage || s.Drill))
			if s.verifying() {
				closed = it.State == ItemDone // only a whole copy is switched to
			}
			if it.Kind == kind && !closed && open == "" {
				open = map[string]string{KindDatabase: PhaseDatabases, KindGitServer: PhaseFiles, KindImage: PhaseImages, KindService: PhaseServices}[kind]
			}
		}
	}
	if open == "" && !s.DNSDone && !s.verifying() {
		open = PhaseDNS
	}
	if open != "" {
		if s.Phase != open {
			r.update(ctx, func(s *State) { s.Phase = open })
		}
		return
	}
	if s.verifying() {
		r.switchOver(ctx)
		return
	}
	at := r.clock()
	r.update(ctx, func(s *State) {
		s.Phase, s.FinishedAt, s.Problem = PhaseDone, &at, ""
		s.Active = s.Drill
	})
	r.Log.Info("recovery finished", "drill", s.Drill)
	if !s.Drill && r.Finished != nil {
		r.Finished(ctx)
	}
}

// Retry starts an item again now, a database optionally up to an earlier
// moment.
func (r *Runner) Retry(ctx context.Context, id string, target *time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.Gate.State()
	if !s.Active || s.FinishedAt != nil {
		return errors.New("no recovery is running")
	}
	found := false
	for _, it := range s.Items {
		// Only what is not under way: starting a database again that is up
		// would restore over it.
		if it.ID != id || (it.State != ItemFailed && it.State != ItemLost && it.State != ItemWaiting) {
			continue
		}
		if target != nil && it.Kind != KindDatabase {
			continue
		}
		found = true
		it.State, it.Attempts, it.RetryAt, it.Detail = ItemWaiting, 0, nil, "asked to try again"
		if target != nil {
			t := target.UTC()
			it.TargetTime, it.Action = &t, actionRestore
		}
		r.set(ctx, it)
	}
	if !found {
		return fmt.Errorf("nothing to try again for %q (it is unknown, under way or recovered)", id)
	}
	return nil
}
