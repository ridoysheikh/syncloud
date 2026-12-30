package dbs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ridoysheikh/syncloud/internal/backup"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/events"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/metrics"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/ports"
	"github.com/ridoysheikh/syncloud/internal/secgroup"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

const (
	// TopicDatabase carries a View when a database changes ({id, deleted} on delete).
	TopicDatabase = "database.updated"
	// lostAfter is how long a member's node may be not ready before a
	// replica or sentinel is replaced elsewhere.
	lostAfter = 5 * time.Minute
	// pendingResend re-sends a member's spec while it is not up.
	pendingResend = 30 * time.Second
	probeEvery    = 5 * time.Second
)

// ErrInvalid wraps validation errors.
type ErrInvalid struct{ Err error }

func (e ErrInvalid) Error() string { return e.Err.Error() }

// Manager is the database operator.
type Manager struct {
	// etcdBeat is the etcd heartbeat in use (0: etcd's own), and
	// etcdWantSince how long a different one has been called for.
	etcdBeat      atomic.Int64
	etcdWantSince time.Time

	archives archiveCache

	// Drill reports whether this is a recovery rehearsal: databases are
	// restored but archive nothing; may be nil.
	Drill func() bool
	// Hold reports whether a kind of work waits for a recovery (Phase 29c);
	// may be nil.
	Hold func(kind string) bool
	// DatabaseHeld and BackupHeld report whether a recovery holds a database,
	// or only its backups; may be nil.
	DatabaseHeld, BackupHeld func(id string) bool
	// Standby holds back every write outside the cluster while this
	// controller does not own it (Phase 29c); may be nil.
	Standby func() (string, bool)
	// Thaw reports whether a database a move froze may take writes again;
	// nil: it may.
	Thaw func(id string) bool
	// HeldStatus says why a held database waits ("" or nil: for the
	// recovery).
	HeldStatus func(id string) string
	// pgAdminFn and the waits of a move are set by tests.
	pgAdminFn                       func(context.Context, store.Database) (pgAdmin, error)
	movePoll, archiveWait, stopWait time.Duration
	st                              *store.Store
	gw                              *agentgw.Gateway
	wl                              *workload.Manager
	nodes                           *nodes.Registry
	box                             *secrets.Box
	bus                             *events.Bus
	log                             *slog.Logger
	now                             func() time.Time

	// DNS returns a node's discovery resolver and search domains for a
	// member of the environment (nil without the private network).
	DNS func(nodeID, project, env string) (servers, search []string)
	// Exec runs a command in a member's container; may be nil. retagged is
	// when each member's tags were last written.
	Exec     func(ctx context.Context, nodeID, taskID string, command []string) error
	retagged map[string]time.Time
	// up is when this controller began watching, tried the last restore of
	// each database on another server (elsewhere.go).
	up    time.Time
	tried map[string]time.Time
	// Distances are the measured round trips between nodes, by ID (nil
	// without the private network).
	Distances func(context.Context) map[[2]string]time.Duration
	// OnChange runs when endpoints or members change (service directory).
	OnChange func()
	// Recovery is the storage everything is backed up to by default; nil or
	// false when it is not set up.
	Recovery func() (backup.Storage, bool)
	// OnLifecycle runs when a database is created or deleted, or its keys
	// change: a controller backup must carry it soon.
	OnLifecycle func()
	// OnNetworkChange runs when the set of public endpoints or access lists
	// changes (certificates, host firewall, security policy).
	OnNetworkChange func()
	// PostgresImages maps each PostgreSQL major version to the image of its
	// members and backups; the default version's image also runs the
	// platform etcd.
	PostgresImages map[string]string
	// ResolveImage turns "@registry/…" into a pullable reference with node
	// credentials; RegistryCA is a certificate nodes must trust for it.
	ResolveImage func(image string) (ref, registryAuth string)
	RegistryCA   func(ref string) string
	// BaseDomain returns the platform's base domain ("" = none, so no
	// public endpoints).
	BaseDomain func() string
	// PublicPortRange is where dedicated public ports come from (zero:
	// DefaultPublicPorts).
	PublicPortRange [2]int
	// Ports is the port table (Phase 26): public ports are checked and
	// claimed there, on the shared load balancer (nil: a table of its own).
	Ports *ports.Ledger
	// VIP is a database address's IP when the controller's node is on the
	// private network (Phase 30a): public endpoints then go through it, so
	// they follow a failover without the controller. nil or false: members.
	VIP func(index int) (string, bool)
	// Metrics stores member samples (nil = none).
	Metrics Recorder
	// Containers is a task's current container usage (nil = unknown).
	Containers func(taskID string) (*agentv1.TaskMetrics, bool)
	// Rates is a task's current network and disk throughput (nil = unknown).
	Rates func(taskID string) metrics.Rates
	stats map[string]*statsConn // PostgreSQL statistics, probe loop only
	// S3 resolves a registered S3 endpoint (by name or ID) for WAL-G.
	S3 func(ctx context.Context, endpoint string) (S3Access, error)

	queue  chan string
	qmu    sync.Mutex
	queued map[string]bool
	cl     clients

	portMu sync.Mutex // assignPorts

	mu        sync.Mutex
	live      map[string]*Live // member ID -> last probe
	auto      map[string]*autoState
	etcdUsers map[string]bool      // PostgreSQL clusters whose etcd user exists
	missing   map[string]bool      // PostgreSQL clusters that lost their data
	suspect   map[string]time.Time // since when a cluster's bootstrap has failed
	rolling   map[string]bool      // databases restarting members for a new spec
	// protectErr is why turning a database's backups on failed.
	protectErr map[string]string
	snapMu     sync.Mutex               // one Valkey snapshot or restore at a time
	recordMu   sync.Mutex               // one change of a snapshot record at a time
	etcdUp     bool                     // etcd answered the last reconcile
	etcdWhy    string                   // why etcd cannot grow (logged once)
	pgSlots    map[string]chan struct{} // explorer connection slots per PostgreSQL cluster
	// pgRestarting: PostgreSQL clusters with a member restarting for
	// pending settings (one at a time).
	pgRestarting map[string]bool
}

// Recorder imports Prometheus text samples.
type Recorder interface {
	Import(ctx context.Context, text string) error
}

// Live is what the last probe saw of a member.
type Live struct {
	At       time.Time `json:"at"`
	Role     string    `json:"role"` // master | slave | sentinel
	Info     Info      `json:"-"`
	Error    string    `json:"error,omitempty"`
	LinkUp   bool      `json:"linkUp"`
	LagBytes int64     `json:"lagBytes"`
	// Sentinels: the replicas and other sentinels it knows (failover needs
	// every replica known and a majority of sentinels).
	KnownReplicas, KnownPeers int
	PG                        *PGStats `json:"-"` // a PostgreSQL leader's
}

func New(st *store.Store, gw *agentgw.Gateway, wl *workload.Manager, reg *nodes.Registry, box *secrets.Box, bus *events.Bus, log *slog.Logger) *Manager {
	return &Manager{st: st, gw: gw, wl: wl, nodes: reg, box: box, bus: bus, log: log, now: time.Now,
		queue: make(chan string, 256), queued: map[string]bool{}, live: map[string]*Live{}, auto: map[string]*autoState{}, etcdUsers: map[string]bool{},
		missing: map[string]bool{}, stats: map[string]*statsConn{}, suspect: map[string]time.Time{}, rolling: map[string]bool{}, protectErr: map[string]string{}}
}

// Hooks follow member containers on the agent stream.
func (m *Manager) Hooks() agentgw.Hooks {
	return agentgw.Hooks{OnTaskStatus: m.onTaskStatus, OnConnect: m.onConnect, OnTaskEvent: m.onTaskEvent}
}

func isMember(taskID string) bool {
	return strings.HasPrefix(taskID, MemberPrefix) || strings.HasPrefix(taskID, SentinelPrefix)
}

// ── lifecycle ───────────────────────────────────────────────────────────────

func aad(id string) []byte { return []byte("database:" + id) }

func randomPassword() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func (m *Manager) secrets(d store.Database) (Secrets, error) {
	b, err := m.box.Open(d.Secrets, aad(d.ID))
	if err != nil {
		return Secrets{}, err
	}
	var s Secrets
	return s, json.Unmarshal(b, &s)
}

// CreateRequest is a new database.
type CreateRequest struct {
	Name, Engine, Version string
	// Env is the project environment; nil for a standalone database.
	Env     *store.Environment
	Spec    Spec
	Network Network
	// Exists checks access-list references (nil: not checked).
	Exists func(p secgroup.Peer) bool
	Actor  string
	// Restore creates a PostgreSQL cluster from another one's archive.
	Restore *PgRestore
	// Snapshot creates a Valkey database from a snapshot.
	Snapshot *SnapshotRestore
}

// Create stores a database and starts its members.
func (m *Manager) Create(ctx context.Context, req CreateRequest) (View, error) {
	name := req.Name
	if err := workload.ValidName(name); err != nil {
		return View{}, ErrInvalid{fmt.Errorf("database name %w", err)}
	}
	if len(name) > 29 { // room for "-ro" in a 32-character label
		return View{}, ErrInvalid{errors.New("database name must be at most 29 characters")}
	}
	if err := reservedName(name); err != nil {
		return View{}, ErrInvalid{err}
	}
	if req.Engine == "" {
		req.Engine = EngineValkey
	}
	eng, ok := EngineByName(req.Engine)
	if !ok {
		return View{}, ErrInvalid{fmt.Errorf("unknown engine %q", req.Engine)}
	}
	if !eng.Available {
		return View{}, ErrInvalid{fmt.Errorf("%s is not available yet", eng.Title)}
	}
	version := req.Version
	if version == "" {
		version = eng.DefaultVersion
	}
	if !slices.Contains(eng.Versions, version) {
		return View{}, ErrInvalid{fmt.Errorf("version must be one of %s", strings.Join(eng.Versions, ", "))}
	}
	spec := req.Spec
	spec.ForEngine(eng.Name)
	var restore *RestoreState
	var source store.Database
	var archive *PgArchive
	if req.Restore != nil && eng.Name != EnginePostgres {
		return View{}, ErrInvalid{errors.New("restoring from a backup is for PostgreSQL databases")}
	}
	if req.Restore != nil && req.Restore.Kept != "" {
		r := *req.Restore
		if err := m.resolveKept(ctx, &r); err != nil {
			return View{}, err
		}
		req.Restore = &r
	}
	if req.Restore != nil && req.Restore.Archive != nil {
		if req.Restore.From != "" {
			return View{}, ErrInvalid{errors.New("restore from a database or from an archive, not both")}
		}
		archive = req.Restore.Archive
		rs, major, err := m.planArchiveRestore(ctx, *req.Restore)
		if err != nil {
			return View{}, err
		}
		restore = &rs
		if !slices.Contains(eng.Versions, major) {
			return View{}, ErrInvalid{fmt.Errorf("the archive holds PostgreSQL %s; SynCloud runs %s", major, strings.Join(eng.Versions, ", "))}
		}
		if req.Version != "" && req.Version != major {
			return View{}, ErrInvalid{fmt.Errorf("data files only open with the version that wrote them: the archive holds PostgreSQL %s", major)}
		}
		version = major
		// The new cluster archives under its own prefix (by default to the
		// same endpoint and bucket), never into the source's archive.
		if spec.Postgres.Backup == nil {
			spec.Postgres.Backup = &PgBackupSpec{Endpoint: archive.Endpoint, Bucket: archive.Bucket}
		}
		if b := spec.Postgres.Backup; b.Endpoint == archive.Endpoint && b.Bucket == archive.Bucket && strings.Trim(b.Prefix, "/") == archive.Prefix && b.Prefix != "" {
			return View{}, ErrInvalid{errors.New("postgres.backup.prefix: the new database cannot archive into the archive it restores from")}
		}
	} else if req.Restore != nil {
		src, rs, err := m.planRestore(ctx, *req.Restore)
		if err != nil {
			return View{}, err
		}
		source, restore = src, &rs
		// Data files only open with the major version that wrote them.
		if req.Version != "" && req.Version != src.Version {
			return View{}, ErrInvalid{fmt.Errorf("a restore keeps the source's version (%s)", src.Version)}
		}
		version = src.Version
		// The new cluster archives to the same endpoint and bucket, under
		// its own prefix.
		srcSpec, _ := parseSpec(src.Spec)
		b := *srcSpec.Postgres.Backup
		b.Prefix = ""
		spec.Postgres.Backup = &b
		// The restored data may use the source's add-ons and settings.
		sp := srcSpec.Postgres
		spec.Postgres.Extensions = append(enabledAddons(*sp), spec.Postgres.Extensions...)
		if spec.Postgres.Parameters == nil {
			spec.Postgres.Parameters = sp.Parameters
		}
	}
	if eng.Name == EnginePostgres && spec.Postgres.Extensions == nil {
		spec.Postgres.Extensions = []string{} // plain PostgreSQL: add-ons are opt-in
	}
	if err := spec.Normalize(); err != nil {
		return View{}, ErrInvalid{err}
	}
	if err := m.checkBackupEndpoint(ctx, spec); err != nil {
		return View{}, err
	}
	now := m.now().UTC().Truncate(time.Second)
	d := store.Database{ID: auth.NewID("db_"), Name: name, Engine: eng.Name, Version: version, CreatedAt: now}
	if eng.Name == EnginePostgres {
		m.protectByDefault(d, &spec)
		if restore != nil {
			m.placeRestoredArchive(d, &spec)
		}
	}
	if req.Env != nil {
		if err := m.checkNodes(ctx, req.Env.ProjectID, spec.Nodes); err != nil {
			return View{}, err
		}
		d.EnvironmentID = req.Env.ID
		if p, err := m.st.ProjectByID(ctx, req.Env.ProjectID); err == nil {
			d.Project, d.Environment = p.Name, req.Env.Name
		}
	}
	n := req.Network
	if n.Access == nil {
		n.Access = d.ParseNetwork().Access // the default for its kind
	}
	if err := NormalizeNetwork(&n, req.Exists); err != nil {
		return View{}, ErrInvalid{err}
	}
	n.Public.Port, n.Public.ReadPort = 0, 0 // assigned below, once it exists
	nb, _ := json.Marshal(n)
	d.Network = string(nb)
	secrets := Secrets{Password: randomPassword(), AdminPassword: randomPassword()}
	st := State{MemoryMiB: spec.Memory.Min, Replicas: spec.Replicas.Min, LimitMiB: spec.Memory.Max}
	if eng.Name == EnginePostgres {
		secrets.ReplicationPassword, secrets.RestPassword, secrets.EtcdPassword = randomPassword(), randomPassword(), randomPassword()
		secrets.WalgKey = newWalgKey()
		st.LimitMiB = spec.Memory.Min // the container's size (vertical scaling restarts members)
	}
	if restore != nil && archive == nil {
		// The restored data holds the source's roles: keep their passwords,
		// so Patroni, replicas and apps sign in as before.
		ss, err := m.secrets(source)
		if err != nil {
			return View{}, err
		}
		secrets.Password, secrets.AdminPassword, secrets.ReplicationPassword = ss.Password, ss.AdminPassword, ss.ReplicationPassword
		secrets.RestoreWalgKey = ss.WalgKey
		st.Restore, st.Database = restore, PgDatabase(source)
	}
	if archive != nil {
		// Data from outside: SynCloud's own passwords are signed in, and the
		// app user takes over the database the archive's app uses.
		secrets.RestoreWalgKey = archive.Key
		st.Restore, st.Database = restore, archive.Database
	}
	if req.Snapshot != nil {
		if eng.Name != EngineValkey {
			return View{}, ErrInvalid{errors.New("snapshots are for Valkey databases; PostgreSQL restores from its backups")}
		}
		rs, key, err := m.planSnapshotRestore(ctx, *req.Snapshot)
		if err != nil {
			return View{}, err
		}
		d.Snapshots, secrets.RestoreSnapshotKey = encode(snapRecord{Restore: &rs}), key
	}
	sec, _ := json.Marshal(secrets)
	d.Secrets = m.box.Seal(sec, aad(d.ID))
	d.Spec = encode(spec)
	d.State = encode(st)
	if eng.Name == EnginePostgres {
		// Frozen: later changes go through Patroni's dynamic configuration,
		// so they never change the members' container spec.
		b, _ := json.Marshal(pgDynamicConfig(d, spec, st))
		st.BootstrapDCS = string(b)
		d.State = encode(st)
	}
	if err := m.st.CreateDatabase(ctx, d); errors.Is(err, store.ErrNameTaken) {
		return View{}, ErrInvalid{fmt.Errorf("the name %s is taken (database names are unique in the cluster, and a project database cannot share its name with a service)", name)}
	} else if err != nil {
		return View{}, err
	}
	m.event(ctx, d.ID, "created", "", fmt.Sprintf("%d MiB, %d replicas", spec.Memory.Min, spec.Replicas.Min), "", req.Actor)
	m.lifecycle()
	if restore != nil {
		target := "the end of the archive"
		if restore.TargetTime != nil {
			target = restore.TargetTime.Format(time.RFC3339)
		}
		m.event(ctx, d.ID, "restore", restore.SourceName, d.Name, "from backup "+restore.Backup+" to "+target, req.Actor)
	}
	m.Enqueue(d.ID)
	if n.Public.Enabled {
		if _, err := m.assignPorts(ctx); err != nil {
			m.log.Error("assign public ports", "database", d.Name, "err", err)
		}
	}
	m.networkChanged()
	full, err := m.st.DatabaseByID(ctx, d.ID)
	if err != nil {
		return View{}, err
	}
	return m.View(ctx, full), nil
}

// Update changes a database's spec. Memory and replicas apply online;
// persistence, eviction policy and a higher memory maximum restart the
// members one at a time (replicas first).
func (m *Manager) Update(ctx context.Context, id string, spec Spec, actor string) (View, error) {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return View{}, err
	}
	spec.ForEngine(d.Engine)
	old, _ := parseSpec(d.Spec)
	old.ForEngine(d.Engine)
	if d.Engine == EnginePostgres && spec.Postgres.Extensions == nil {
		spec.Postgres.Extensions = old.Postgres.Extensions
	}
	if d.Engine == EnginePostgres {
		// Removing the backup turns it off on purpose; adding one undoes it.
		switch {
		case spec.Postgres.Backup != nil:
			spec.Postgres.BackupOff = false
		case old.Postgres.Backup != nil:
			spec.Postgres.BackupOff = true
		default:
			spec.Postgres.BackupOff = spec.Postgres.BackupOff || old.Postgres.BackupOff
		}
	}
	if d.Engine == EngineValkey && spec.Backup == nil {
		spec.Backup = old.Backup // left out; empty settings reset them
	}
	if spec.MemoryMode == "" {
		spec.MemoryMode = old.MemoryMode // left out; "shared" changes it
	}
	if spec.Regions == nil {
		spec.Regions = old.Regions // left out; an empty list clears it
	}
	if spec.RestoreAfterMinutes == nil {
		spec.RestoreAfterMinutes = old.RestoreAfterMinutes
	}
	if spec.FailoverAcrossRegions == nil {
		spec.FailoverAcrossRegions = old.FailoverAcrossRegions
	}
	if err := spec.Normalize(); err != nil {
		return View{}, ErrInvalid{err}
	}
	if err := m.checkBackupEndpoint(ctx, spec); err != nil {
		return View{}, err
	}
	if d.Engine == EnginePostgres {
		if err := m.checkAddonsRemoval(ctx, d, *old.Postgres, *spec.Postgres); err != nil {
			return View{}, err
		}
	}
	if !d.Standalone() {
		e, err := m.st.EnvironmentByID(ctx, d.EnvironmentID)
		if err != nil {
			return View{}, err
		}
		if err := m.checkNodes(ctx, e.ProjectID, spec.Nodes); err != nil {
			return View{}, err
		}
	}
	st := parseState(d.State)
	st.MemoryMiB = min(max(st.MemoryMiB, spec.Memory.Min), spec.Memory.Max)
	st.Replicas = min(max(st.Replicas, spec.Replicas.Min), spec.Replicas.Max)
	if spec.Memory.Max > st.LimitMiB || spec.Memory.Max < st.LimitMiB/2 {
		st.LimitMiB = spec.Memory.Max // containers are recreated, one at a time
	}
	if d.Engine == EnginePostgres {
		if b := old.Postgres.Backup; b != nil && !sameArchive(d, b, spec.Postgres.Backup) {
			// What is archived there stays, and so does the way to open it.
			sec, err := m.secrets(d)
			if err != nil {
				return View{}, err
			}
			if err := m.keepArchive(ctx, d, b, sec); err != nil {
				return View{}, err
			}
		}
	}
	now := m.now().UTC()
	if err := m.st.SetDatabaseSpec(ctx, id, encode(spec), now); err != nil {
		return View{}, err
	}
	if err := m.st.SetDatabaseState(ctx, id, encode(st)); err != nil {
		return View{}, err
	}
	if b, ob := backupSummary(spec), backupSummary(old); b != ob {
		m.event(ctx, id, "backups", ob, b, "", actor)
	}
	if old.Memory != spec.Memory || old.Replicas != spec.Replicas {
		m.event(ctx, id, "settings", fmt.Sprintf("memory %d–%d MiB, replicas %d–%d", old.Memory.Min, old.Memory.Max, old.Replicas.Min, old.Replicas.Max),
			fmt.Sprintf("memory %d–%d MiB, replicas %d–%d", spec.Memory.Min, spec.Memory.Max, spec.Replicas.Min, spec.Replicas.Max), "", actor)
	}
	m.Enqueue(id)
	d, _ = m.st.DatabaseByID(ctx, id)
	return m.View(ctx, d), nil
}

// checkNodes keeps a database within its project's allowed nodes.
func (m *Manager) checkNodes(ctx context.Context, projectID string, nodes []string) error {
	p, err := m.st.ProjectByID(ctx, projectID)
	if err != nil || len(p.Nodes) == 0 {
		return err
	}
	for _, n := range nodes {
		if !slices.Contains(p.Nodes, n) {
			return ErrInvalid{fmt.Errorf("node %s is not allowed in project %s (allowed: %s)", n, p.Name, strings.Join(p.Nodes, ", "))}
		}
	}
	return nil
}

// Delete removes a database: its members stop and their volumes are deleted.
func (m *Manager) Delete(ctx context.Context, id string) error {
	if err := m.st.MarkDatabaseDeleting(ctx, id, m.now().UTC()); err != nil {
		return err
	}
	m.Enqueue(id)
	return nil
}

// Failover promotes a replica (Sentinel picks the most up-to-date one).
func (m *Manager) Failover(ctx context.Context, id string) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	st := parseState(d.State)
	if st.Replicas == 0 {
		return ErrInvalid{errors.New("the database has no replica to fail over to")}
	}
	sec, err := m.secrets(d)
	if err != nil {
		return err
	}
	if d.Engine == EnginePostgres {
		if err := m.pgSwitchover(ctx, d, sec, ""); err != nil {
			return err
		}
		m.event(ctx, id, "failover", "m"+strconv.Itoa(st.Primary), "", "switchover requested", "user")
		return nil
	}
	members, err := m.st.DatabaseMembers(ctx, id)
	if err != nil {
		return err
	}
	var last error = errors.New("no sentinel is reachable")
	for _, s := range members {
		if s.Kind != KindSentinel || s.IP == "" || s.State != store.TaskRunning {
			continue
		}
		cl := m.cl.get(addr(s.IP, SentinelPort), "", sec.AdminPassword)
		if last = cl.Do(ctx, "SENTINEL", "FAILOVER", d.Name).Err(); last == nil {
			m.event(ctx, id, "failover", "m"+strconv.Itoa(st.Primary), "", "requested", "user")
			return nil
		}
	}
	return last
}

func (m *Manager) event(ctx context.Context, id, kind, from, to, reason, actor string) {
	if err := m.st.AddDatabaseEvent(ctx, store.DatabaseEvent{DatabaseID: id, At: m.now().UTC(), Kind: kind, From: from, To: to, Reason: reason, Actor: actor}); err != nil {
		m.log.Warn("database event", "err", err)
	}
}

// backupHeld reports whether a recovery holds a database's backups.
func (m *Manager) backupHeld(id string) bool {
	return m.BackupHeld != nil && m.BackupHeld(id)
}

// ── reconciling ─────────────────────────────────────────────────────────────

// Enqueue asks for a reconcile of one database.
func (m *Manager) Enqueue(id string) {
	m.qmu.Lock()
	defer m.qmu.Unlock()
	if m.queued[id] {
		return
	}
	m.queued[id] = true
	select {
	case m.queue <- id:
	default:
		delete(m.queued, id)
	}
}

// Run reconciles on demand, and probes and reconciles everything every 5s.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(probeEvery)
	defer t.Stop()
	// Public databases from before dedicated ports get theirs.
	if changed, err := m.assignPorts(ctx); err != nil {
		m.log.Error("assign public ports", "err", err)
	} else if changed {
		m.networkChanged()
	}
	m.probeAll(ctx) // know every database's state right after a restart
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-m.queue:
			m.qmu.Lock()
			delete(m.queued, id)
			m.qmu.Unlock()
			m.reconcile(ctx, id)
		case <-t.C:
			m.probeAll(ctx)
		}
	}
}

func (m *Manager) probeAll(ctx context.Context) {
	dbs, err := m.st.ListDatabases(ctx)
	if err != nil {
		m.log.Error("list databases", "err", err)
		return
	}
	m.reconcileEtcd(ctx)
	live := map[string]bool{}
	for _, d := range dbs {
		live[d.ID] = true
	}
	for id := range m.stats {
		if !live[id] {
			m.closeStats(id)
		}
	}
	answers := m.askEvery(ctx, dbs)
	for _, d := range dbs {
		m.read(ctx, d, answers[d.ID])
		m.reconcile(ctx, d.ID)
		if m.DatabaseHeld != nil && m.DatabaseHeld(d.ID) {
			continue // nothing is scheduled on a database that waits
		}
		m.elsewhere(ctx, d)
		if d.Engine == EngineValkey {
			m.autoscale(ctx, d.ID)
			m.restoreTick(ctx, d)
			m.snapshotTick(ctx, d)
		}
		if d.Engine == EnginePostgres {
			m.backupTick(ctx, d)
		}
	}
}

func (m *Manager) reconcile(ctx context.Context, id string) {
	d, err := m.st.DatabaseByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return
	} else if err != nil {
		m.log.Error("load database", "database", id, "err", err)
		return
	}
	spec, err := parseSpec(d.Spec)
	if err != nil {
		m.log.Error("database spec", "database", id, "err", err)
		return
	}
	st := parseState(d.State)
	sec, err := m.secrets(d)
	if err != nil {
		m.log.Error("database secrets", "database", id, "err", err)
		return
	}
	members, err := m.st.DatabaseMembers(ctx, id)
	if err != nil {
		m.log.Error("database members", "database", id, "err", err)
		return
	}
	now := m.now().UTC()
	changed := false

	if d.Deleting {
		if err := m.keep(ctx, d, spec, sec); err != nil {
			m.log.Error("keep the backup of a deleted database", "database", d.Name, "err", err)
			return // tried again next time: the key must not be lost
		}
		if d.Engine == EnginePostgres && m.etcdHealthy() {
			// Skipped while etcd does not answer; what is left is unused.
			m.dropEtcdUser(ctx, d)
		}
		for _, mb := range members {
			// A node that cannot be told now removes the container and
			// volume when it reports in again (onConnect).
			m.sendStop(mb, []string{Volume(d, mb.Kind, mb.Ordinal)})
			_ = m.st.DeleteDatabaseMember(ctx, mb.ID)
		}
		_ = m.st.DeleteSetting(ctx, frozenKey(id))
		if err := m.st.DeleteDatabase(ctx, id, now); err != nil && !errors.Is(err, store.ErrNotFound) {
			m.log.Error("delete database", "database", id, "err", err)
			return
		}
		m.log.Info("database deleted", "database", d.Name)
		m.lifecycle()
		m.mu.Lock()
		for _, mb := range members {
			delete(m.live, mb.ID)
		}
		delete(m.auto, id)
		delete(m.missing, id)
		delete(m.suspect, id)
		delete(m.rolling, id)
		m.mu.Unlock()
		m.bus.Publish(TopicDatabase, map[string]any{"id": id, "deleted": true})
		m.changed()
		m.networkChanged()
		return
	}

	if m.DatabaseHeld != nil && m.DatabaseHeld(id) {
		// Nothing is placed, sent or removed before the recovery gets to it.
		why := "waiting for the recovery"
		if m.HeldStatus != nil {
			if s := m.HeldStatus(id); s != "" {
				why = s
			}
		}
		if why != d.Status {
			_ = m.st.SetDatabaseStatus(ctx, id, why)
			m.publish(ctx, id)
		}
		return
	}

	if st.LimitMiB == 0 {
		st.LimitMiB = spec.Memory.Max
	}
	if st.Home == "" {
		// Before any takeover can move the primary (place.go).
		if home := m.homeRegion(ctx, d, spec, st, dataMembers(members)); home != "" {
			st.Home = home
			_ = m.st.SetDatabaseState(ctx, id, encode(st))
		}
	}

	if d.Engine == EnginePostgres && !m.etcdUserReady(id) {
		// Patroni needs its etcd user before any member starts. While etcd
		// does not answer, wait without calling it: its timeouts would hold
		// up every other database's reconcile.
		err := errors.New(m.etcdWaiting(ctx))
		if m.etcdHealthy() {
			err = m.ensureEtcdUser(ctx, d, sec)
		}
		if err != nil {
			if why := "waiting for the platform etcd: " + err.Error(); why != d.Status {
				_ = m.st.SetDatabaseStatus(ctx, id, why)
				m.publish(ctx, id)
			}
			return
		}
		m.mu.Lock()
		m.etcdUsers[id] = true
		m.mu.Unlock()
	}
	var data, sents []store.DatabaseMember
	for _, mb := range members {
		// A replica or sentinel whose node is gone for good is replaced.
		n, ok := m.nodes.Get(mb.NodeID)
		gone := !ok || (n.Status == store.NodeNotReady && now.Sub(n.StatusAt) > lostAfter && !m.nodes.Held(mb.NodeID))
		if gone && !(mb.Kind == KindData && (mb.Ordinal == st.Primary || len(members) == 1)) {
			m.log.Warn("replacing database member on a lost node", "database", d.Name, "member", mb.ID)
			_ = m.st.DeleteDatabaseMember(ctx, mb.ID)
			m.event(ctx, id, "member", memberName(mb), "", "its node is lost; replaced on another node", "operator")
			changed = true
			continue
		}
		if mb.Kind == KindData {
			data = append(data, mb)
		} else {
			sents = append(sents, mb)
		}
	}

	status := ""
	place := func(kind string, ordinal int, avoid []string) bool {
		res := spec.CPU
		mem := memberReservation(spec, st)
		if kind == KindSentinel {
			res, mem = 0.02, 16
		}
		ws := workload.Spec{Resources: workload.Resources{CPU: res, Memory: mem, MemoryMode: spec.MemoryMode}, Placement: workload.Placement{Strategy: "spread", Nodes: spec.Nodes}}
		ws = ws.WithProjectNodes(m.projectNodes(ctx, d.EnvironmentID))
		// The home region and another zone first (place.go).
		region := m.homeRegion(ctx, d, spec, st, data)
		peers := data
		if kind == KindSentinel {
			peers = sents
		}
		var taken []string
		for _, x := range peers {
			taken = append(taken, m.regionOf(x.NodeID))
		}
		if kind == KindData {
			region = memberRegion(region, spec.Regions, taken, freeIn(m.nodes.List(), region, avoid))
		} else {
			region = fewest(sentinelRegions(region, spec.Regions, m.readyRegions(), across(spec)), taken)[0]
		}
		var nodeID, why string
		for _, a := range memberAvoid(m.nodes.List(), avoid, region) {
			if nodeID, why = m.wl.PlaceSpec(ctx, ws.Avoiding(a)); nodeID != "" {
				break
			}
		}
		if nodeID == "" && len(avoid) > 0 {
			// Fewer nodes than members (one server): share a node rather
			// than run none. A replica there still serves reads and
			// survives a crashed container, though not a lost node; the
			// view says so (SameNode).
			nodeID, why = m.wl.PlaceSpec(ctx, ws.Avoiding(nil))
		}
		if nodeID == "" {
			status = fmt.Sprintf("cannot place %s %d: %s", kind, ordinal, why)
			return false
		}
		mb := store.DatabaseMember{ID: auth.NewID(MemberPrefix), DatabaseID: id, Kind: kind, Ordinal: ordinal, NodeID: nodeID,
			Desired: "running", State: store.TaskPending, CreatedAt: now.Truncate(time.Second)}
		if kind == KindSentinel {
			mb.ID = auth.NewID(SentinelPrefix)
		}
		if err := m.st.CreateDatabaseMember(ctx, mb); err != nil {
			m.log.Error("create database member", "database", id, "err", err)
			return false
		}
		m.send(ctx, d, spec, st, sec, &mb)
		changed = true
		if kind == KindData {
			data = append(data, mb)
		} else {
			sents = append(sents, mb)
		}
		return true
	}
	nodesOf := func(ms []store.DatabaseMember) []string {
		var out []string
		for _, x := range ms {
			if n, ok := m.nodes.Get(x.NodeID); ok {
				out = append(out, n.Name)
			}
		}
		return out
	}

	// Sentinels first, so new data members find the primary through them.
	wantSentinels := 0
	if spec.HasSentinels() {
		wantSentinels = Sentinels
	}
	for ord := 0; ord < wantSentinels; ord++ {
		if !slices.ContainsFunc(sents, func(x store.DatabaseMember) bool { return x.Ordinal == ord }) {
			place(KindSentinel, ord, nodesOf(sents))
		}
	}
	for _, s := range sents {
		if s.Ordinal >= wantSentinels {
			m.remove(ctx, d, s)
			changed = true
		}
	}

	// Data members: the primary plus the current replica count.
	want := 1 + st.Replicas
	sort.Slice(data, func(i, j int) bool { return data[i].Ordinal < data[j].Ordinal })
	for len(data) < want {
		ord := 0
		for slices.ContainsFunc(data, func(x store.DatabaseMember) bool { return x.Ordinal == ord }) {
			ord++
		}
		if !place(KindData, ord, nodesOf(data)) {
			break
		}
		sort.Slice(data, func(i, j int) bool { return data[i].Ordinal < data[j].Ordinal })
	}
	for len(data) > want {
		// Remove the newest replica; never the primary.
		i := len(data) - 1
		if data[i].Ordinal == st.Primary {
			i--
		}
		if i < 0 {
			break
		}
		m.remove(ctx, d, data[i])
		data = slices.Delete(data, i, i+1)
		changed = true
	}

	// Send specs: new or not yet started members, and changed specs one at a
	// time (replicas and sentinels first; the primary after a failover).
	rolling := false
	for _, mb := range append(slices.Clone(sents), primaryLast(data, st.Primary)...) {
		ts := m.taskSpec(d, spec, st, sec, mb)
		h := specHash(ts)
		switch {
		case mb.SpecHash == "", m.needsResend(mb.NodeID, mb.State, mb.UpdatedAt, now):
			m.send(ctx, d, spec, st, sec, &mb)
		case mb.SpecHash != h && !m.connected(mb.NodeID):
			// Part of the spec (the node's resolver) is only known while the
			// node is connected, e.g. not yet after a controller restart;
			// a restart could not be sent anyway.
			continue
		case mb.SpecHash != h && sameBuild(ts, mb.SpecHash):
			mb.SpecHash = h
			if err := m.st.UpdateDatabaseMember(ctx, mb, mb.UpdatedAt); err != nil {
				m.log.Warn("update database member", "member", mb.ID, "err", err)
			}
		case mb.SpecHash != h && !rolling:
			if !m.allRunning(data, sents, mb.ID) {
				rolling = true // wait for the cluster to be whole again
				continue
			}
			if mb.Kind == KindData && mb.Ordinal == st.Primary && len(data) > 1 && (len(sents) > 0 || d.Engine == EnginePostgres) {
				if err := m.Failover(ctx, id); err != nil {
					m.log.Warn("failover before restarting the primary", "database", d.Name, "err", err)
				}
				rolling = true
				continue
			}
			m.log.Info("restarting database member with a new spec", "database", d.Name, "member", memberName(mb))
			m.send(ctx, d, spec, st, sec, &mb)
			rolling = true
		}
	}

	m.mu.Lock()
	m.rolling[id] = rolling
	m.mu.Unlock()
	if status != d.Status {
		_ = m.st.SetDatabaseStatus(ctx, id, status)
		changed = true
	}
	if encode(st) != d.State {
		_ = m.st.SetDatabaseState(ctx, id, encode(st))
		changed = true
	}
	if changed {
		m.publish(ctx, id)
		m.changed()
	}
}

func (m *Manager) allRunning(data, sents []store.DatabaseMember, except string) bool {
	for _, x := range append(slices.Clone(data), sents...) {
		if x.ID != except && x.State != store.TaskRunning {
			return false
		}
	}
	return true
}

func (m *Manager) projectNodes(ctx context.Context, envID string) []string {
	if envID == "" {
		return nil // standalone: any node
	}
	e, err := m.st.EnvironmentByID(ctx, envID)
	if err != nil {
		return nil
	}
	p, err := m.st.ProjectByID(ctx, e.ProjectID)
	if err != nil {
		return nil
	}
	return p.Nodes
}

// needsResend reports whether a member's spec must go to its node again: it
// has not started, or it stopped or failed to start. Docker's restart policy
// does not cover those two, and the state may be stale if the agent missed an
// event; the agent starts the container, or reports that it is running.
func (m *Manager) needsResend(nodeID, state string, updatedAt, now time.Time) bool {
	if now.Sub(updatedAt) <= pendingResend {
		return false
	}
	switch state {
	case store.TaskPending:
		return true
	case store.TaskExited, store.TaskFailed, store.TaskStopped:
		// Stopped: reported removed although it is still wanted, as after a
		// move cancelled while it stopped.
		// Only to a connected node: the spec's resolver is only known then.
		return m.connected(nodeID)
	}
	return false
}

func (m *Manager) connected(nodeID string) bool {
	n, ok := m.nodes.Get(nodeID)
	return ok && n.Connected
}

func (m *Manager) taskSpec(d store.Database, spec Spec, st State, sec Secrets, mb store.DatabaseMember) *agentv1.TaskSpec {
	var dns, search []string
	if m.DNS != nil {
		dns, search = m.DNS(mb.NodeID, d.Project, d.Environment)
	}
	if d.Engine == EnginePostgres {
		if r := parseRebuild(d.Rebuild).Rebuild; r != nil {
			// Rebuilt from its own archive, with its own key.
			source := r.Source
			st.Restore, sec.RestoreWalgKey = &source, sec.WalgKey
		}
		if m.Drill != nil && m.Drill() && spec.Postgres != nil {
			// A rehearsal reads the archive and writes none.
			pg := *spec.Postgres
			pg.Backup = nil
			spec.Postgres = &pg
		}
		walg, err := m.walgEnv(context.Background(), d, spec, st, sec)
		if err != nil {
			m.log.Warn("WAL-G settings", "database", d.Name, "err", err)
		}
		return pgTaskSpec(m.pgImage(d.Version), d, spec, st, sec, mb, EtcdHosts(), dns, search, walg)
	}
	return taskSpec(d, spec, st, sec, mb, dns, search)
}

// memberSpec is what a member is sent, and the hash it is compared by.
func (m *Manager) memberSpec(d store.Database, spec Spec, st State, sec Secrets, mb store.DatabaseMember) (*agentv1.TaskSpec, string, error) {
	ts := m.taskSpec(d, spec, st, sec, mb)
	hash := specHash(ts)
	if d.Engine == EnginePostgres {
		// Where the members are, also after the hash (place.go).
		if mb.Kind == KindData {
			if err := setTags(ts, m.memberTags(context.Background(), d, spec, st, mb)); err != nil {
				return nil, "", err
			}
		}
		// After the hash: upgrading restarts no running member. Never sent
		// without it, so a member cannot start empty by accident. A rebuild
		// under way keeps its restore.
		if err := protectPgSpec(ts, st.HasData() && !parseRebuild(d.Rebuild).rebuilding()); err != nil {
			return nil, "", err
		}
	}
	return ts, hash, nil
}

// resolve fills in how the node pulls the image. It runs after the spec
// hash is taken: pull credentials rotate, the member does not change.
func (m *Manager) resolve(ts *agentv1.TaskSpec) *agentv1.TaskSpec {
	if m.ResolveImage != nil {
		ts.Image, ts.RegistryAuth = m.ResolveImage(ts.Image)
	}
	if m.RegistryCA != nil {
		ts.RegistryCa = m.RegistryCA(ts.Image)
	}
	return ts
}

func (m *Manager) send(ctx context.Context, d store.Database, spec Spec, st State, sec Secrets, mb *store.DatabaseMember) {
	if m.waitsForHome(ctx, d, spec, st, *mb) {
		return // asked again at the next reconcile
	}
	ts, hash, err := m.memberSpec(d, spec, st, sec, *mb)
	if err != nil {
		m.log.Error("protect database member", "member", mb.ID, "err", err)
		return
	}
	mb.SpecHash = hash
	m.resolve(ts)
	if err := m.st.UpdateDatabaseMember(ctx, *mb, m.now().UTC()); err != nil {
		m.log.Warn("update database member", "member", mb.ID, "err", err)
	}
	err = m.gw.Send(mb.NodeID, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_RunTask{RunTask: &agentv1.RunTask{Spec: ts}}})
	if err != nil && !errors.Is(err, agentgw.ErrNotConnected) {
		m.log.Warn("send database member", "member", mb.ID, "err", err)
	}
}

// remove stops a member for good and deletes its volume.
func (m *Manager) remove(ctx context.Context, d store.Database, mb store.DatabaseMember) {
	m.log.Info("removing database member", "database", d.Name, "member", memberName(mb))
	m.sendStop(mb, []string{Volume(d, mb.Kind, mb.Ordinal)})
	_ = m.st.DeleteDatabaseMember(ctx, mb.ID)
	m.mu.Lock()
	delete(m.live, mb.ID)
	m.mu.Unlock()
	if mb.IP != "" {
		m.cl.forget(addr(mb.IP, Port))
		m.cl.forget(addr(mb.IP, SentinelPort))
	}
}

func (m *Manager) sendStop(mb store.DatabaseMember, volumes []string) {
	// The volume is recorded until the node reports the task removed, so a
	// stop that never arrives is repeated when the node reconnects.
	for _, v := range volumes {
		o := store.DatabaseOrphan{TaskID: mb.ID, NodeID: mb.NodeID, Volume: v, CreatedAt: m.now().UTC()}
		if err := m.st.AddDatabaseOrphan(context.Background(), o); err != nil {
			m.log.Warn("record member volume", "member", mb.ID, "err", err)
		}
	}
	err := m.gw.Send(mb.NodeID, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_StopTask{StopTask: &agentv1.StopTask{
		TaskId: mb.ID, TimeoutSeconds: 20, Remove: true, RemoveVolumes: volumes}}})
	if err != nil && !errors.Is(err, agentgw.ErrNotConnected) {
		m.log.Warn("stop database member", "member", mb.ID, "err", err)
	}
}

func memberName(mb store.DatabaseMember) string {
	if mb.Kind == KindSentinel {
		return "s" + strconv.Itoa(mb.Ordinal)
	}
	return "m" + strconv.Itoa(mb.Ordinal)
}

func (m *Manager) lifecycle() {
	if m.OnLifecycle != nil {
		m.OnLifecycle()
	}
}

func (m *Manager) changed() {
	if m.OnChange != nil {
		m.OnChange()
	}
}

func (m *Manager) publish(ctx context.Context, id string) {
	if d, err := m.st.DatabaseByID(ctx, id); err == nil {
		m.bus.Publish(TopicDatabase, m.View(ctx, d))
	}
}

// ── agent events ────────────────────────────────────────────────────────────

func stateOf(s agentv1.TaskState) string {
	switch s {
	case agentv1.TaskState_TASK_STATE_RUNNING:
		return store.TaskRunning
	case agentv1.TaskState_TASK_STATE_PULLING:
		return store.TaskPulling
	case agentv1.TaskState_TASK_STATE_STARTING:
		return store.TaskStarting
	case agentv1.TaskState_TASK_STATE_EXITED:
		return store.TaskExited
	case agentv1.TaskState_TASK_STATE_FAILED:
		return store.TaskFailed
	case agentv1.TaskState_TASK_STATE_REMOVED:
		return store.TaskStopped
	}
	return store.TaskPending
}

func (m *Manager) onTaskStatus(node store.Node, s *agentv1.TaskStatus) {
	if strings.HasPrefix(s.GetTaskId(), EtcdPrefix) {
		m.onEtcdStatus(node, s)
		return
	}
	if strings.HasPrefix(s.GetTaskId(), BackupPrefix) {
		m.onBackupStatus(node, s)
		return
	}
	if !isMember(s.GetTaskId()) {
		return
	}
	ctx := context.Background()
	mb, err := m.st.DatabaseMemberByID(ctx, s.GetTaskId())
	if errors.Is(err, store.ErrNotFound) {
		orphan, oerr := m.st.DatabaseOrphanByTask(ctx, s.GetTaskId())
		if s.GetState() == agentv1.TaskState_TASK_STATE_REMOVED {
			if oerr == nil {
				_ = m.st.DeleteDatabaseOrphan(ctx, orphan.TaskID)
			}
			return
		}

		// Left over from a removed member or database: remove it, with its
		// volume when the removal recorded one. Otherwise the volume stays
		// unless the operator removes it on purpose.
		if stop, volumes := m.unknownMember(ctx, s.GetTaskId()); stop {
			_ = m.gw.Send(node.ID, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_StopTask{StopTask: &agentv1.StopTask{
				TaskId: s.GetTaskId(), TimeoutSeconds: 10, Remove: true, RemoveVolumes: volumes}}})
		}
		return
	} else if err != nil {
		return
	}
	state := stateOf(s.GetState())
	ip := s.GetIp()
	if state != store.TaskRunning {
		ip = ""
	}
	if mb.State == state && mb.IP == ip && mb.Error == s.GetError() {
		return
	}
	if mb.IP != "" && mb.IP != ip {
		m.cl.forget(addr(mb.IP, Port))
		m.cl.forget(addr(mb.IP, SentinelPort))
	}
	mb.State, mb.IP, mb.Error = state, ip, s.GetError()
	if err := m.st.UpdateDatabaseMember(ctx, mb, m.now().UTC()); err != nil {
		m.log.Warn("update database member", "member", mb.ID, "err", err)
		return
	}
	m.publish(ctx, mb.DatabaseID)
	m.changed()
	m.Enqueue(mb.DatabaseID)
}

// unknownMember decides what to do with a member container no record names:
// whether to stop it, and which volumes to remove with it. During a recovery
// it may be newer than the restored records, so only one that was given up on
// is stopped, and no volume is removed.
func (m *Manager) unknownMember(ctx context.Context, taskID string) (stop bool, volumes []string) {
	orphan, err := m.st.DatabaseOrphanByTask(ctx, taskID)
	known := err == nil
	if known && orphan.Volume == "" {
		return true, nil
	}
	if m.Hold != nil && m.Hold("cleanup") {
		return false, nil
	}
	// The volume goes only when the removal recorded one.
	if known {
		return true, []string{orphan.Volume}
	}
	return true, nil
}

// onConnect reconciles a node's database containers with its members.
func (m *Manager) onConnect(c agentgw.Conn) {
	ctx := context.Background()
	mine, err := m.st.NodeDatabaseMembers(ctx, c.Node.ID)
	if err != nil {
		return
	}
	known := map[string]bool{}
	for _, mb := range mine {
		known[mb.ID] = true
	}
	seen := map[string]bool{}
	etcdSeen := map[string]bool{}
	for _, s := range c.Hello.GetTasks() {
		if strings.HasPrefix(s.GetTaskId(), EtcdPrefix) {
			etcdSeen[s.GetTaskId()] = true
			m.onEtcdStatus(c.Node, s)
			continue
		}
		if strings.HasPrefix(s.GetTaskId(), BackupPrefix) {
			m.onBackupStatus(c.Node, s)
			continue
		}
		if !isMember(s.GetTaskId()) {
			continue
		}
		seen[s.GetTaskId()] = true
		m.onTaskStatus(c.Node, s)
	}
	if orphans, err := m.st.NodeDatabaseOrphans(ctx, c.Node.ID); err == nil {
		for _, o := range orphans {
			if seen[o.TaskID] || etcdSeen[o.TaskID] {
				continue // stopped with its volume above
			}
			if o.Volume == "" { // only its container was to go, and it has
				_ = m.st.DeleteDatabaseOrphan(ctx, o.TaskID)
				continue
			}
			if m.Hold != nil && m.Hold("cleanup") {
				continue // no volume is removed during a recovery
			}
			// The container is already gone; remove the volume left behind.
			volumes := m.orphanVolumes(ctx, c.Node.ID, o)
			if volumes == nil { // in use again: there is nothing left over
				_ = m.st.DeleteDatabaseOrphan(ctx, o.TaskID)
				continue
			}
			err := m.gw.Send(c.Node.ID, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_StopTask{StopTask: &agentv1.StopTask{
				TaskId: o.TaskID, TimeoutSeconds: 10, Remove: true, RemoveVolumes: volumes}}})
			if err == nil {
				_ = m.st.DeleteDatabaseOrphan(ctx, o.TaskID)
			}
		}
	}
	for _, mb := range mine {
		if !seen[mb.ID] {
			// The container is missing (e.g. the node was reinstalled): start it again.
			mb.SpecHash = ""
			_ = m.st.UpdateDatabaseMember(ctx, mb, m.now().UTC())
			m.Enqueue(mb.DatabaseID)
		}
	}
	if ems, err := m.st.EtcdMembers(ctx); err == nil {
		for _, em := range ems {
			if em.NodeID == c.Node.ID && !etcdSeen[em.ID] {
				em.SpecHash = "" // resent by the next etcd reconcile
				_ = m.st.UpdateEtcdMember(ctx, em, m.now().UTC())
			}
		}
	}
}

// ── usage and directory ─────────────────────────────────────────────────────

// Usage is what every database member takes on its node, for the scheduler.
func (m *Manager) Usage(ctx context.Context) map[string]workload.Usage {
	out := map[string]workload.Usage{}
	dbs, err := m.st.ListDatabases(ctx)
	if err != nil {
		return out
	}
	byID := map[string]store.Database{}
	for _, d := range dbs {
		byID[d.ID] = d
	}
	members, err := m.st.AllDatabaseMembers(ctx)
	if err != nil {
		return out
	}
	for _, mb := range members {
		d, ok := byID[mb.DatabaseID]
		if !ok {
			continue
		}
		u := out[mb.NodeID]
		u.Count++
		spec, _ := parseSpec(d.Spec)
		cpu, mem := 0.02, 16 // a sentinel
		if mb.Kind != KindSentinel {
			cpu, mem = spec.CPU, memberReservation(spec, parseState(d.State))
		}
		u.CPU += cpu
		u.Expected += mem
		if spec.MemoryMode == workload.ResourceReserved {
			u.Reserved += mem
		}
		if mb.State != store.TaskRunning {
			u.Starting += mem
		}
		out[mb.NodeID] = u
	}
	return out
}

// Directory is what discovery publishes for databases: the read-write and
// read-only VIPs, and DNS names for the endpoints and every member.
func (m *Manager) Directory(ctx context.Context, vip func(index int) string, pool store.IndexPool, cooldown time.Duration) ([]*agentv1.VirtualService, []*agentv1.DNSRecord) {
	var svcs []*agentv1.VirtualService
	var recs []*agentv1.DNSRecord
	dbs, err := m.st.ListDatabases(ctx)
	if err != nil {
		return nil, nil
	}
	now := m.now()
	if ems, err := m.st.EtcdMembers(ctx); err == nil {
		for _, em := range ems {
			if em.IP != "" && em.State == store.TaskRunning {
				recs = append(recs, &agentv1.DNSRecord{Name: EtcdHost(em.Ordinal), Ips: []string{em.IP}})
			}
		}
	}
	for _, d := range dbs {
		if d.Deleting {
			continue
		}
		members, err := m.st.DatabaseMembers(ctx, d.ID)
		if err != nil {
			continue
		}
		for _, mb := range members {
			if mb.IP != "" && mb.State == store.TaskRunning {
				recs = append(recs, &agentv1.DNSRecord{Name: memberHost(d, mb.Kind, mb.Ordinal), Ips: []string{mb.IP}})
			}
		}
		primary, replicas := m.endpoints(ctx, d)
		rw, ro, err := m.st.EnsureDatabaseVIPs(ctx, d.ID, pool, cooldown, now)
		if err != nil {
			m.log.Error("database VIPs", "database", d.ID, "err", err)
			continue
		}
		rwIP, roIP := vip(rw), vip(ro)
		recs = append(recs, &agentv1.DNSRecord{Name: Host(d), Ips: []string{rwIP}}, &agentv1.DNSRecord{Name: ReadHost(d), Ips: []string{roIP}})
		short := strings.TrimPrefix(d.ID, "db_")
		port := portOf(d)
		w := &agentv1.VirtualPort{Protocol: "tcp", Port: uint32(port)}
		if primary != "" {
			w.Backends = []string{addr(primary, port)}
		}
		r := &agentv1.VirtualPort{Protocol: "tcp", Port: uint32(port)}
		for _, ip := range replicas {
			r.Backends = append(r.Backends, addr(ip, port))
		}
		if len(r.Backends) == 0 {
			r.Backends = w.Backends // no replica: reads go to the primary
		}
		sort.Strings(r.Backends)
		if lc := m.leaderCheck(d, members); lc != nil {
			w.Leader, r.Leader, r.Replicas = lc, lc, true
		}
		svcs = append(svcs, &agentv1.VirtualService{Id: "dbw" + short, Vip: rwIP, Ports: []*agentv1.VirtualPort{w}},
			&agentv1.VirtualService{Id: "dbr" + short, Vip: roIP, Ports: []*agentv1.VirtualPort{r}})
	}
	return svcs, recs
}

func (m *Manager) etcdUserReady(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.etcdUsers[id]
}

func (m *Manager) liveOf(id string) *Live {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.live[id]
}

// MemberNodes is which node each running data member's address is on.
func (m *Manager) MemberNodes(ctx context.Context) map[string]string {
	out := map[string]string{}
	all, err := m.st.ListDatabases(ctx)
	if err != nil {
		return out
	}
	for _, d := range all {
		members, err := m.st.DatabaseMembers(ctx, d.ID)
		if err != nil {
			continue
		}
		for _, mb := range members {
			if mb.Kind == KindData && mb.IP != "" {
				out[mb.IP] = mb.NodeID
			}
		}
	}
	return out
}

// primaryLast orders members for restarting one at a time: the primary after
// the others, so that the database switches over once.
func primaryLast(members []store.DatabaseMember, primary int) []store.DatabaseMember {
	out := slices.Clone(members)
	slices.SortStableFunc(out, func(a, b store.DatabaseMember) int {
		switch {
		case (a.Ordinal == primary) == (b.Ordinal == primary):
			return 0
		case a.Ordinal == primary:
			return 1
		}
		return -1
	})
	return out
}
