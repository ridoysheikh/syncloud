// Package dr keeps every kind of data backed up to the recovery storage
// (Phase 29b): it turns protection on where it is missing, one change at a
// time, and reports what is protected and what is at risk.
package dr

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/gitserver"
	"github.com/ridoysheikh/syncloud/internal/regstorage"
)

// States of an item.
const (
	StateProtected = "protected"
	StateAtRisk    = "at-risk"
	StateNotNeeded = "not-needed"
)

// Item is one thing that holds data.
type Item struct {
	Kind       string     `json:"kind"` // controller | postgres | valkey | gitserver | registry
	ID         string     `json:"id,omitempty"`
	Name       string     `json:"name"`
	Owner      string     `json:"owner,omitempty"` // project/environment of a database
	State      string     `json:"state"`
	Reason     string     `json:"reason,omitempty"`
	Location   string     `json:"location,omitempty"`
	LastBackup *time.Time `json:"lastBackup,omitempty"`
}

// Backups is the controller's backups.
type Backups interface {
	Recovery() (backup.Storage, bool)
	Config() (backup.Config, bool)
	Status() backup.Status
	Standby() (reason string, held bool)
}

// Databases are the managed databases.
type Databases interface {
	ProtectionItems(ctx context.Context) []Item
	UnprotectedIDs(ctx context.Context) []string
	Protect(ctx context.Context, id string) error
	Rolling(ctx context.Context) bool
}

// Registry is where the registry keeps its images.
type Registry interface {
	Status(ctx context.Context) regstorage.Status
	Start(ctx context.Context, to regstorage.Target, actor string) (regstorage.Status, error)
}

// GitServer is the built-in Git server.
type GitServer interface {
	Status() gitserver.Status
	DumpState() (at, tried time.Time, err error)
}

// Actor is who makes the changes this package starts.
const Actor = "syncloud"

// registryRetry is the wait after a failed move of the registry,
// protectRetry after a database whose backups could not be turned on.
const (
	registryRetry = 6 * time.Hour
	protectRetry  = time.Hour
)

type Manager struct {
	// Hold reports whether a kind of work waits for a recovery (Phase 29c);
	// may be nil.
	Hold func(kind string) bool
	// NodeAddresses lists the nodes' public addresses (storage on them is
	// inside the cluster).
	NodeAddresses func(ctx context.Context) []string

	backups Backups
	dbs     Databases
	reg     Registry
	git     GitServer
	log     *slog.Logger
	now     func() time.Time

	mu       sync.Mutex
	regTried time.Time
	regErr   error
	failed   map[string]time.Time // database ID -> when turning it on failed
}

func New(b Backups, d Databases, r Registry, g GitServer, log *slog.Logger) *Manager {
	return &Manager{backups: b, dbs: d, reg: r, git: g, log: log, now: time.Now}
}

// Run turns protection on where it is missing, every minute.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Tick(ctx)
		}
	}
}

// Tick makes at most one change to each kind of data.
func (m *Manager) Tick(ctx context.Context) {
	if m.Hold != nil && m.Hold("protect") {
		return
	}
	rec, ok := m.backups.Recovery()
	if _, held := m.backups.Standby(); !ok || held {
		return
	}
	if m.dbs != nil && !m.dbs.Rolling(ctx) {
		m.protectNext(ctx)
	}
	m.moveRegistry(ctx, rec)
}

// protectNext turns backups on for one database, passing over those that
// failed recently.
func (m *Manager) protectNext(ctx context.Context) {
	for _, id := range m.dbs.UnprotectedIDs(ctx) {
		m.mu.Lock()
		at, failed := m.failed[id]
		m.mu.Unlock()
		if failed && m.now().Sub(at) < protectRetry {
			continue
		}
		err := m.dbs.Protect(ctx, id)
		m.mu.Lock()
		if err != nil {
			if m.failed == nil {
				m.failed = map[string]time.Time{}
			}
			m.failed[id] = m.now()
		} else {
			delete(m.failed, id)
		}
		m.mu.Unlock()
		if err != nil {
			m.log.Warn("protect a database", "database", id, "err", err)
			continue
		}
		m.log.Info("database now backed up to the recovery storage", "database", id)
		return
	}
}

// inside reports whether the recovery storage runs on this cluster.
func (m *Manager) inside(ctx context.Context) bool {
	c, ok := m.backups.Config()
	if !ok {
		return false
	}
	var nodes []string
	if m.NodeAddresses != nil {
		nodes = m.NodeAddresses(ctx)
	}
	return backup.InsideCluster(c.Endpoint, nodes)
}

// moveRegistry moves the registry's images to the recovery storage, unless
// a person kept them on disk on purpose.
func (m *Manager) moveRegistry(ctx context.Context, rec backup.Storage) {
	if m.reg == nil {
		return
	}
	st := m.reg.Status(ctx)
	if st.Driver != regstorage.DriverDisk || keptOnDisk(st) || (st.Switch != nil && st.Switch.State == "running") || m.inside(ctx) {
		return
	}
	m.mu.Lock()
	wait := !m.regTried.IsZero() && m.now().Sub(m.regTried) < registryRetry
	m.mu.Unlock()
	if wait {
		return
	}
	to := regstorage.Target{Driver: regstorage.DriverS3, Endpoint: rec.EndpointID, Bucket: rec.Bucket, Prefix: rec.Path("syncloud-registry")}
	_, err := m.reg.Start(ctx, to, Actor)
	m.mu.Lock()
	m.regTried, m.regErr = m.now(), err
	m.mu.Unlock()
	if err != nil {
		m.log.Warn("move the registry to the recovery storage", "err", err)
	}
}

// keptOnDisk: the last switch moved the images to disk at a person's request.
func keptOnDisk(st regstorage.Status) bool {
	return st.Switch != nil && st.Switch.To.Driver == regstorage.DriverDisk && st.Switch.Actor != Actor
}

// Items is every thing that holds data and whether it is protected.
func (m *Manager) Items(ctx context.Context) []Item {
	items := []Item{m.controller(ctx)}
	if m.dbs != nil {
		items = append(items, m.dbs.ProtectionItems(ctx)...)
	}
	if m.git != nil && m.git.Status().Enabled {
		items = append(items, m.gitItem())
	}
	if m.reg != nil {
		items = append(items, m.registryItem(ctx))
	}
	return items
}

// fresh reports whether a backup at t is recent for a schedule of every:
// within two periods and a margin.
func fresh(t *time.Time, every time.Duration, now time.Time) bool {
	return t != nil && now.Sub(*t) <= 2*every+time.Hour
}

func (m *Manager) controller(ctx context.Context) Item {
	it := Item{Kind: "controller", Name: "Controller", State: StateAtRisk}
	c, ok := m.backups.Config()
	if !ok {
		it.Reason = "backups are off: set up the recovery storage under Settings → Backups"
		return it
	}
	it.Location = "s3://" + c.Bucket + "/" + c.Prefix
	if reason, held := m.backups.Standby(); held {
		it.Reason = "this controller is on standby: " + reason
		return it
	}
	st := m.backups.Status()
	it.LastBackup = st.LastSuccessAt
	every := time.Duration(c.IntervalMinutes) * time.Minute
	switch {
	case m.inside(ctx):
		it.Reason = "the storage runs on this cluster, so it would be lost with it"
	case st.LastSuccessAt == nil:
		it.Reason = "no backup has succeeded yet"
		if st.LastError != "" {
			it.Reason += ": " + st.LastError
		}
	case m.now().Sub(*st.LastSuccessAt) > 2*every+5*time.Minute:
		it.Reason = "the last backup is from " + st.LastSuccessAt.Format(time.RFC3339)
		if st.LastError != "" {
			it.Reason += "; the newest failed: " + st.LastError
		}
	default:
		it.State, it.Reason = StateProtected, ""
		if _, ok := m.backups.Recovery(); !ok {
			it.State, it.Reason = StateAtRisk, "backups use keys entered by hand; the rest of the data needs an S3 connection"
		}
	}
	return it
}

func (m *Manager) gitItem() Item {
	it := Item{Kind: "gitserver", Name: "Git server", State: StateAtRisk}
	at, tried, err := m.git.DumpState()
	if !at.IsZero() {
		it.LastBackup = &at
	}
	if _, ok := m.backups.Recovery(); !ok {
		it.Reason = "no recovery storage"
		return it
	}
	switch {
	case fresh(it.LastBackup, 24*time.Hour, m.now()):
		it.State = StateProtected
	case err != nil && !tried.IsZero():
		it.Reason = "the last dump failed: " + err.Error()
	default:
		it.Reason = "no recent dump"
	}
	return it
}

func (m *Manager) registryItem(ctx context.Context) Item {
	it := Item{Kind: "registry", Name: "Registry images", State: StateAtRisk}
	st := m.reg.Status(ctx)
	if st.Driver == regstorage.DriverS3 {
		it.State, it.Location = StateProtected, fmt.Sprintf("s3://%s/%s", st.Bucket, st.Prefix)
		if rec, ok := m.backups.Recovery(); ok && st.Endpoint == rec.EndpointID && m.inside(ctx) {
			it.State, it.Reason = StateAtRisk, "the storage runs on this cluster, so the images would be lost with it"
		}
		return it
	}
	it.Reason = "the images are on this server's disk"
	if m.inside(ctx) {
		it.Reason += "; the recovery storage runs on this cluster, so they are not moved there"
	}
	if keptOnDisk(st) {
		it.Reason += ", where they were moved on purpose"
	}
	m.mu.Lock()
	err := m.regErr
	m.mu.Unlock()
	if err != nil {
		it.Reason += "; moving them to the recovery storage failed: " + err.Error()
	} else if st.Switch != nil && st.Switch.State == "failed" && st.Switch.Message != "" {
		it.Reason += "; the last move failed: " + st.Switch.Message
	}
	return it
}
