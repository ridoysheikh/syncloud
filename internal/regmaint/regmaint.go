// Package regmaint keeps the private registry tidy (§5.10): it applies
// repository lifecycle policies and then runs registry garbage collection,
// on a schedule or on demand, and logs every run.
package regmaint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ridoysheikh/syncloud/internal/backup"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/builds"
	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/execrelay"
	"github.com/ridoysheikh/syncloud/internal/registry"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/system"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// TopicRun carries a store.GCRun whenever a run starts or finishes.
const TopicRun = "registry.gc"

const (
	registryTask = "sys-registry"
	storageDir   = "/var/lib/registry"
	configFile   = "/etc/distribution/config.yml"
)

var (
	// ErrBusy means a run is already in progress.
	ErrBusy = errors.New("a registry cleanup is already running")
	// ErrNoRegistry means the registry system task is not running.
	ErrNoRegistry = errors.New("the registry is not running on the controller node")
	// ErrSwitching means the registry is switching storage.
	ErrSwitching = errors.New("the registry is switching storage")
)

// ErrInvalid wraps validation errors.
type ErrInvalid struct{ Err error }

func (e ErrInvalid) Error() string { return e.Err.Error() }

type Manager struct {
	// Hold reports whether a kind of work waits for a recovery (Phase 29c);
	// may be nil.
	Hold func(kind string) bool
	// Standby holds back every write outside the cluster while this
	// controller does not own it (Phase 29c); may be nil.
	Standby func() (string, bool)
	st      *store.Store
	browser *registry.Browser
	sys     *system.Manager
	exec    *execrelay.Relay
	wl      *workload.Manager
	bus     *events.Bus
	log     *slog.Logger
	// RegistryHosts are the hostnames task definitions may use for the
	// private registry besides "@registry/".
	RegistryHosts func() []string
	// Every is the time between scheduled runs.
	Every time.Duration
	// StorageSize measures the registry's storage (nil = the local volume).
	StorageSize func(ctx context.Context) (int64, error)
	now         func() time.Time

	mu        sync.Mutex
	running   bool
	switching bool // the lock is held by a storage switch

	usageMu   sync.Mutex
	usage     *Usage
	usageDone time.Time
}

func New(st *store.Store, b *registry.Browser, sys *system.Manager, ex *execrelay.Relay, wl *workload.Manager, bus *events.Bus, log *slog.Logger) *Manager {
	return &Manager{st: st, browser: b, sys: sys, exec: ex, wl: wl, bus: bus, log: log, Every: 24 * time.Hour, now: time.Now,
		RegistryHosts: func() []string { return nil }}
}

// Policy is a repository's lifecycle policy.
type Policy struct {
	Repository string          `json:"repository"`
	Rules      []registry.Rule `json:"rules"`
	UpdatedAt  time.Time       `json:"updatedAt"`
}

func (m *Manager) GetPolicy(ctx context.Context, repo string) (Policy, error) {
	p, err := m.st.LifecyclePolicy(ctx, repo)
	if err != nil {
		return Policy{}, err
	}
	out := Policy{Repository: p.Repository, UpdatedAt: p.UpdatedAt}
	return out, json.Unmarshal([]byte(p.Rules), &out.Rules)
}

func (m *Manager) SetPolicy(ctx context.Context, repo string, rules []registry.Rule, actor string) (Policy, error) {
	if repo == "" || strings.ContainsAny(repo, " :@") {
		return Policy{}, ErrInvalid{errors.New("invalid repository name")}
	}
	if registry.IsSystemRepo(repo) {
		return Policy{}, ErrInvalid{errors.New("the platform's own images have no lifecycle policy")}
	}
	if err := registry.ValidateRules(rules); err != nil {
		return Policy{}, ErrInvalid{err}
	}
	b, _ := json.Marshal(rules)
	now := m.now().UTC().Truncate(time.Second)
	if err := m.st.PutLifecyclePolicy(ctx, store.LifecyclePolicy{Repository: repo, Rules: string(b), UpdatedAt: now, UpdatedBy: actor}); err != nil {
		return Policy{}, err
	}
	return Policy{Repository: repo, Rules: rules, UpdatedAt: now}, nil
}

// Preview is a dry run of rules against a repository's images.
type Preview struct {
	Images []registry.Decision `json:"images"`
	// Expire counts the images that would be deleted.
	Expire int `json:"expire"`
	// FreesBytes estimates what their deletion frees: layers no kept image
	// shares.
	FreesBytes int64 `json:"freesBytes"`
}

// Preview evaluates rules against a repository's images without deleting.
func (m *Manager) Preview(ctx context.Context, repo string, rules []registry.Rule) (Preview, error) {
	if err := registry.ValidateRules(rules); err != nil {
		return Preview{}, ErrInvalid{err}
	}
	ds, err := m.evaluate(ctx, repo, rules, nil)
	if err != nil {
		return Preview{}, err
	}
	p := Preview{Images: ds, FreesBytes: registry.FreesBytes(ds)}
	for _, d := range ds {
		if d.Expire {
			p.Expire++
		}
	}
	return p, nil
}

// evaluate decides what rules do with repo's images, as the cleanup would
// now. used is the set of images services depend on (nil = look it up).
func (m *Manager) evaluate(ctx context.Context, repo string, rules []registry.Rule, used refs) ([]registry.Decision, error) {
	images, err := m.browser.Images(ctx, repo)
	if err != nil {
		return nil, err
	}
	if used == nil {
		if used, err = m.inUse(ctx); err != nil {
			return nil, err
		}
	}
	// Age counts from the last push, not from the image's build time.
	if stats, err := m.st.ImageStatsFor(ctx, repo); err == nil {
		pushed := map[string]*time.Time{}
		for _, st := range stats {
			pushed[st.Digest] = st.LastPushedAt
		}
		for i := range images {
			images[i].PushedAt = pushed[images[i].Digest]
		}
	}
	// An image keeps only its commit id once a newer build moves the branch
	// tag; the builds table remembers which branch each id came from.
	var lineage func(string) []string
	if refs, err := m.st.BuildRefs(ctx, repo); err == nil {
		lineage = func(tag string) []string {
			if b, ok := refs[tag]; ok {
				return []string{builds.RefTag(b.Ref)}
			}
			return nil
		}
	}
	return registry.Evaluate(images, rules, registry.Options{InUse: used.checker(repo, images), Lineage: lineage}, m.now()), nil
}

// refs are the image references services depend on, per repository.
type refs map[string]struct{ tags, digests map[string]bool }

func (r refs) add(repo, tag, digest string) {
	e, ok := r[repo]
	if !ok {
		e.tags, e.digests = map[string]bool{}, map[string]bool{}
	}
	if tag != "" {
		e.tags[tag] = true
	}
	if digest != "" {
		e.digests[digest] = true
	}
	r[repo] = e
}

// checker reports whether a digest of repo is in use; tags are resolved
// to digests through images.
func (r refs) checker(repo string, images []registry.Image) func(string) bool {
	e := r[repo]
	digests := map[string]bool{}
	for d := range e.digests {
		digests[d] = true
	}
	for _, img := range images {
		if e.tags[img.Tag] && img.Digest != "" {
			digests[img.Digest] = true
		}
	}
	return func(d string) bool { return digests[d] }
}

// inUse collects private-registry images of each service's latest
// revisions, as many as its project's rollback window (Phase 15a, at least
// the current and previous one), and of in-flight deployments.
func (m *Manager) inUse(ctx context.Context) (refs, error) {
	out := refs{}
	services, err := m.st.ListServices(ctx)
	if err != nil {
		return nil, err
	}
	window := map[string]int{}
	if projects, err := m.st.ListProjects(ctx); err == nil {
		for _, p := range projects {
			window[p.Name] = p.RollbackWindow
		}
	}
	hosts := m.RegistryHosts()
	for _, sv := range services {
		keep := max(window[sv.Project], 2)
		revs := map[int]bool{}
		for rev := max(sv.Revision-keep+1, 1); rev <= sv.Revision; rev++ {
			revs[rev] = true
		}
		if d, err := m.st.ActiveDeployment(ctx, sv.ID); err == nil {
			revs[d.FromRev], revs[d.ToRev] = true, true
		}
		for rev := range revs {
			if rev < 1 {
				continue
			}
			spec, err := m.wl.SpecFor(ctx, sv.ID, rev)
			if err != nil {
				continue
			}
			if repo, tag, digest, ok := registry.ParseRef(spec.Image, hosts); ok {
				out.add(repo, tag, digest)
			}
		}
	}
	return out, nil
}

// Usage is what the registry's storage holds, split by repository.
type Usage struct {
	registry.Usage
	// StorageBytes is the size of the registry's storage as the machine
	// measures it; nil when it cannot be measured now.
	StorageBytes *int64 `json:"storageBytes"`
	// UnreferencedBytes is what no tag reaches (untagged manifests and
	// orphaned layers) and the next cleanup frees; nil with StorageBytes.
	UnreferencedBytes *int64    `json:"unreferencedBytes"`
	MeasuredAt        time.Time `json:"measuredAt"`
}

const usageTTL = time.Minute

// InvalidateUsage drops the kept measurement: images were deleted.
func (m *Manager) InvalidateUsage() {
	m.usageMu.Lock()
	m.usage = nil
	m.usageMu.Unlock()
}

// Usage walks the registry and measures its storage. Results are kept for a
// minute, so several dashboards do not repeat the walk; refresh forces one.
func (m *Manager) Usage(ctx context.Context, refresh bool) (Usage, error) {
	m.usageMu.Lock()
	defer m.usageMu.Unlock()
	if m.usage != nil && !refresh && m.now().Sub(m.usageDone) < usageTTL {
		return *m.usage, nil
	}
	u, err := m.browser.Usage(ctx)
	if err != nil {
		return Usage{}, err
	}
	out := Usage{Usage: u, MeasuredAt: m.now().UTC()}
	// Measuring runs a command in the registry container; without the task
	// (or while it restarts) only the walk is shown.
	if t, ok := m.sys.Task(registryTask); ok && t.State == "running" && m.sys.NodeID() != "" {
		mctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if n, err := m.storageSize(mctx); err == nil {
			out.StorageBytes = &n
			free := max(n-u.ReferencedBytes, 0)
			out.UnreferencedBytes = &free
		}
	}
	m.usage, m.usageDone = &out, m.now()
	return out, nil
}

// ImageAvailable reports whether a service image can still be pulled:
// images outside the private registry are assumed to be.
func (m *Manager) ImageAvailable(ctx context.Context, image string) (bool, error) {
	repo, tag, digest, ok := registry.ParseRef(image, m.RegistryHosts())
	if !ok {
		return true, nil
	}
	ref := tag
	if digest != "" {
		ref = digest
	}
	return m.browser.HasImage(ctx, repo, ref)
}

// Running reports whether a run is in progress.
func (m *Manager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running && !m.switching
}

// Acquire takes the registry maintenance lock for a storage switch (Phase
// 19): cleanups and switches never overlap. Release frees it.
func (m *Manager) Acquire() error { return m.acquire(true) }

func (m *Manager) acquire(switching bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.running && m.switching:
		return ErrSwitching
	case m.running:
		return ErrBusy
	}
	m.running, m.switching = true, switching
	return nil
}

func (m *Manager) Release() {
	m.mu.Lock()
	m.running, m.switching = false, false
	m.mu.Unlock()
}

// Start begins a run in the background.
func (m *Manager) Start(trigger string) (store.GCRun, error) {
	if m.Hold != nil && m.Hold("regmaint") {
		return store.GCRun{}, backup.ErrRecovering
	}
	if err := backup.StandbyError(m.Standby); err != nil {
		return store.GCRun{}, err
	}
	if t, ok := m.sys.Task(registryTask); !ok || t.State != "running" || m.sys.NodeID() == "" {
		return store.GCRun{}, ErrNoRegistry
	}
	if err := m.acquire(false); err != nil {
		return store.GCRun{}, err
	}
	run := store.GCRun{ID: auth.NewID("gc_"), Trigger: trigger, Status: "running", StartedAt: m.now().UTC().Truncate(time.Second)}
	if err := m.st.CreateGCRun(context.Background(), run); err != nil {
		m.Release()
		return store.GCRun{}, err
	}
	m.bus.Publish(TopicRun, run)
	go m.run(run)
	return run, nil
}

// Run starts scheduled runs until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	_ = m.st.FailRunningGCRuns(ctx, m.now())
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if backup.StandbyError(m.Standby) != nil || m.Hold != nil && m.Hold("regmaint") {
			continue
		}
		runs, err := m.st.GCRuns(ctx, 1)
		if err != nil || (len(runs) == 1 && m.now().Sub(runs[0].StartedAt) < m.Every) {
			continue
		}
		if _, err := m.Start("schedule"); err != nil && !errors.Is(err, ErrNoRegistry) && !errors.Is(err, ErrBusy) && !errors.Is(err, ErrSwitching) {
			m.log.Warn("scheduled registry cleanup", "err", err)
		}
	}
}

// Expired is one image a run deleted.
type Expired struct {
	Repository string   `json:"repository"`
	Tag        string   `json:"tag"`
	Tags       []string `json:"tags"`
	Digest     string   `json:"digest"`
	SizeBytes  int64    `json:"sizeBytes"`
	Reason     string   `json:"reason"`
	// Outcome is deleted, failed (Error says why) or in-use (the rules
	// selected the image but a service runs or can roll back to it).
	Outcome string `json:"outcome"`
	Error   string `json:"error,omitempty"`
}

// Outcomes of an expired image, plus the notes a run records per repository.
const (
	OutcomeDeleted = "deleted"
	OutcomeFailed  = "failed"
	OutcomeInUse   = "in-use"
	// OutcomeSkipped: the repository was left alone (Reason says why).
	OutcomeSkipped = "skipped"
	// OutcomeSummary: what the rules did across one repository.
	OutcomeSummary = "summary"
)

// DefaultRepo names the default policy, applied to every repository that has
// no policy of its own.
const DefaultRepo = "*"

func (m *Manager) run(run store.GCRun) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	defer m.Release()
	expired, perr := m.applyPolicies(ctx)
	reclaimed, gerr := m.collect(ctx)
	now := m.now().UTC().Truncate(time.Second)
	details, _ := json.Marshal(expired)
	deleted := 0
	for _, e := range expired {
		if e.Outcome == OutcomeDeleted {
			deleted++
		}
	}
	run.Status, run.Expired, run.ReclaimedBytes, run.Details, run.FinishedAt = "succeeded", deleted, reclaimed, string(details), &now
	var msgs []string
	for _, e := range []error{perr, gerr} {
		if e != nil {
			run.Status = "failed"
			msgs = append(msgs, e.Error())
		}
	}
	run.Message = strings.Join(msgs, "; ")
	_ = m.st.FinishGCRun(context.Background(), run)
	m.InvalidateUsage()
	m.bus.Publish(TopicRun, run)
	m.log.Info("registry cleanup finished", "status", run.Status, "expired", run.Expired, "reclaimed_bytes", run.ReclaimedBytes, "message", run.Message)
}

// applyPolicies deletes the images each repository's policy expires: its
// own, else the default. Every repository gets a note in the result, so a
// run never leaves the question why nothing was deleted.
func (m *Manager) applyPolicies(ctx context.Context) ([]Expired, error) {
	policies, err := m.st.ListLifecyclePolicies(ctx)
	if err != nil {
		return nil, err
	}
	own := map[string]store.LifecyclePolicy{}
	for _, p := range policies {
		own[p.Repository] = p
	}
	repos, err := m.browser.Repositories(ctx)
	if err != nil {
		return nil, err
	}
	used, err := m.inUse(ctx)
	if err != nil {
		return nil, err
	}
	parse := func(p store.LifecyclePolicy) ([]registry.Rule, error) {
		var rules []registry.Rule
		if err := json.Unmarshal([]byte(p.Rules), &rules); err != nil {
			return nil, err
		}
		return rules, registry.ValidateRules(rules)
	}
	var defRules []registry.Rule
	var defErr error
	if p, ok := own[DefaultRepo]; ok {
		defRules, defErr = parse(p)
	}
	expired := []Expired{}
	var errs []string
	for _, rp := range repos {
		if registry.IsSystemRepo(rp.Name) {
			continue
		}
		note := func(outcome, reason string) {
			expired = append(expired, Expired{Repository: rp.Name, Outcome: outcome, Reason: reason})
		}
		var rules []registry.Rule
		switch p, ok := own[rp.Name]; {
		case ok:
			if rules, err = parse(p); err != nil {
				note(OutcomeSkipped, "its lifecycle policy is invalid ("+err.Error()+"): nothing was deleted")
				errs = append(errs, rp.Name+": invalid lifecycle policy")
				continue
			}
		case defErr != nil:
			note(OutcomeSkipped, "the default policy is invalid ("+defErr.Error()+"): nothing was deleted")
			continue
		case defRules != nil:
			rules = defRules
		default:
			note(OutcomeSkipped, "no lifecycle policy, and no default policy: nothing is ever deleted from this repository")
			continue
		}
		decisions, err := m.evaluate(ctx, rp.Name, rules, used)
		if err != nil {
			errs = append(errs, rp.Name+": "+err.Error())
			note(OutcomeSkipped, "could not read the repository: "+err.Error())
			continue
		}
		var deleted, failed, inUse, unmatched, cache int
		for _, d := range decisions {
			e := Expired{Repository: rp.Name, Tag: d.Tag, Tags: d.Tags, Digest: d.Digest, SizeBytes: d.SizeBytes, Reason: d.Reason}
			switch {
			case d.WouldExpire:
				e.Outcome = OutcomeInUse
				inUse++
			case d.Expire:
				// One manifest delete removes every tag of the image.
				if err := m.browser.DeleteTag(ctx, rp.Name, d.Tag); err != nil {
					e.Outcome, e.Error = OutcomeFailed, err.Error()
					failed++
					errs = append(errs, fmt.Sprintf("%s:%s: %v", rp.Name, d.Tag, err))
					m.log.Warn("registry cleanup: delete failed", "repository", rp.Name, "tag", d.Tag, "err", err)
				} else {
					e.Outcome = OutcomeDeleted
					deleted++
				}
			case d.Cache:
				cache++
				continue
			default:
				if d.Rule == 0 {
					unmatched++
				}
				continue
			}
			expired = append(expired, e)
		}
		src := "its own policy"
		if _, ok := own[rp.Name]; !ok {
			src = "the default policy"
		}
		sum := fmt.Sprintf("%d images under %s: %d deleted", len(decisions)-cache, src, deleted)
		if failed > 0 {
			sum += fmt.Sprintf(", %d failed", failed)
		}
		if inUse > 0 {
			sum += fmt.Sprintf(", %d kept because a service runs or can roll back to them", inUse)
		}
		if unmatched > 0 {
			sum += fmt.Sprintf(", %d kept because no rule matches them", unmatched)
		}
		kept := len(decisions) - cache - deleted - failed - inUse - unmatched
		sum += fmt.Sprintf(", %d kept by the rules", kept)
		expired = append(expired, Expired{Repository: rp.Name, Outcome: OutcomeSummary, Reason: sum})
	}
	if len(errs) > 0 {
		return expired, errors.New(strings.Join(errs, "; "))
	}
	return expired, nil
}

// collect runs registry garbage collection with the registry read-only
// (pulls keep working) and returns the bytes freed.
func (m *Manager) collect(ctx context.Context) (int64, error) {
	if err := m.SetReadOnly(ctx, true); err != nil {
		return 0, err
	}
	defer func() { _ = m.SetReadOnly(context.Background(), false) }()
	sizeBefore, err := m.storageSize(ctx)
	if err != nil {
		return 0, err
	}
	if err := m.checkMarks(ctx); err != nil {
		return 0, err
	}
	out, code, err := m.Execute(ctx, []string{"registry", "garbage-collect", "--delete-untagged", configFile})
	if err != nil {
		return 0, err
	}
	if code != 0 {
		return 0, fmt.Errorf("garbage collection exited with %d: %s", code, lastLine(out))
	}
	sizeAfter, err := m.storageSize(ctx)
	if err != nil {
		return 0, err
	}
	return max(sizeBefore-sizeAfter, 0), nil
}

var marksRE = regexp.MustCompile(`(\d+) blobs marked, (\d+) blobs and (\d+) manifests eligible for deletion`)

// checkMarks runs garbage collection as a dry run first and refuses to
// collect when it would keep nothing although images exist: an S3 provider
// that lists objects wrongly makes every blob look unused (Phase 19).
func (m *Manager) checkMarks(ctx context.Context) error {
	out, code, err := m.Execute(ctx, []string{"registry", "garbage-collect", "--dry-run", "--delete-untagged", configFile})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("garbage collection dry run exited with %d: %s", code, lastLine(out))
	}
	mm := marksRE.FindSubmatch(out)
	if mm == nil {
		return fmt.Errorf("garbage collection dry run: unexpected output: %s", lastLine(out))
	}
	if string(mm[1]) != "0" {
		return nil
	}
	repos, err := m.browser.Repositories(ctx)
	if err != nil {
		return err
	}
	if len(repos) > 0 {
		return fmt.Errorf("garbage collection would delete every image although %d repositories have tags; nothing was deleted (the storage may not list objects correctly)", len(repos))
	}
	return nil
}

// SetReadOnly switches every registry in or out of read-only maintenance
// mode. Read-only waits until every one runs again: when one does not confirm
// it, all are made writable again and the error names it. Writable again
// waits for the leader's only.
func (m *Manager) SetReadOnly(ctx context.Context, ro bool) error {
	before := map[string]string{}
	for _, r := range m.sys.Replicas(registryTask) {
		before[r.Node] = r.ContainerID
	}
	m.sys.SetRegistryReadOnly(ro)
	if !ro {
		return m.waitRestarted(ctx, before, 1)
	}
	err := m.waitRestarted(ctx, before, 0)
	if err != nil {
		m.sys.SetRegistryReadOnly(false)
	}
	return err
}

// WaitRestarted waits until the leader's registry runs in a container other
// than old.
func (m *Manager) WaitRestarted(ctx context.Context, old string) error {
	before := map[string]string{}
	if r := m.sys.Replicas(registryTask); len(r) > 0 {
		before[r[0].Node] = old
	}
	return m.waitRestarted(ctx, before, 1)
}

// waitRestarted waits for the first count registries (0: all of them), the
// leader's first.
func (m *Manager) waitRestarted(ctx context.Context, before map[string]string, count int) error {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		var waiting []string
		replicas := m.sys.Replicas(registryTask)
		if count > 0 {
			replicas = replicas[:min(count, len(replicas))]
		}
		for _, r := range replicas {
			if !r.Connected || r.State != "running" || r.ContainerID == "" || r.ContainerID == before[r.Node] {
				waiting = append(waiting, r.Node)
			}
		}
		if len(waiting) == 0 {
			return nil
		}
		late := fmt.Errorf("the registry on %s did not restart in time", strings.Join(waiting, ", "))
		if !time.Now().Before(deadline) {
			return late
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", late, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (m *Manager) storageSize(ctx context.Context) (int64, error) {
	if m.StorageSize != nil {
		return m.StorageSize(ctx)
	}
	return m.DiskSize(ctx)
}

// DiskSize is the size of the registry's local volume.
func (m *Manager) DiskSize(ctx context.Context) (int64, error) {
	out, code, err := m.Execute(ctx, []string{"du", "-sk", storageDir})
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(out))
	if code != 0 || len(f) == 0 {
		return 0, fmt.Errorf("measure registry storage: %s", lastLine(out))
	}
	kib, err := strconv.ParseInt(f[0], 10, 64)
	return kib * 1024, err
}

// Execute runs a command in the registry container and returns its output.
func (m *Manager) Execute(ctx context.Context, cmd []string) ([]byte, int, error) {
	s, err := m.exec.Open(m.sys.NodeID(), registryTask, cmd, false, 0, 0)
	if err != nil {
		return nil, 0, err
	}
	defer s.Close()
	var out bytes.Buffer
	for {
		select {
		case <-ctx.Done():
			return out.Bytes(), 0, ctx.Err()
		case o, ok := <-s.Out:
			if !ok {
				return out.Bytes(), 0, errors.New("the exec session ended unexpectedly")
			}
			if o.GetError() != "" {
				return out.Bytes(), 0, errors.New(o.GetError())
			}
			if out.Len() < 1<<20 {
				out.Write(o.GetData())
			}
			if o.GetExited() {
				return out.Bytes(), int(o.GetExitCode()), nil
			}
		}
	}
}

func lastLine(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return lines[len(lines)-1]
}
