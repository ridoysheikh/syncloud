package dbs

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// PostgreSQL (Phase 13): every data member runs Patroni, which manages
// Postgres, elects the leader through the platform etcd and fails over on
// its own. The controller places members, publishes endpoints that follow
// the leader, and creates the app user and database.

const (
	PostgresPort  = 5432
	patroniPort   = 8008
	pgSuperuser   = "syncloud_admin"
	pgReplication = "replicator"
	pgAppUser     = "app"
	// pgDefaultVersion is the major version new databases get.
	pgDefaultVersion = "18"
	pgNamespace      = "/syncloud/pg/"
	minPgMemoryMiB   = 256
	defaultPgMemory  = 512
)

// pgVersions are the offered major versions, newest first.
var pgVersions = []string{"18", "17"}

// pgImage is the image of a major version's members.
func (m *Manager) pgImage(version string) string {
	return m.PostgresImages[version]
}

// PostgresSpec holds the PostgreSQL-only settings.
type PostgresSpec struct {
	// Synchronous mirrors replication.mode != async (older clients set it).
	Synchronous bool `json:"synchronous"`
	// MaxConnections defaults from memory.
	MaxConnections int `json:"maxConnections"`
	// Extensions are the enabled add-ons (§13c2); nil on clusters from
	// before them means all.
	Extensions store.NullList[string] `json:"extensions"`
	// Parameters override PostgreSQL settings from the curated catalog.
	Parameters map[string]string `json:"parameters,omitempty"`
	// Replication is how members replicate and fail over.
	Replication *PgReplicationSpec `json:"replication,omitempty"`
	// Backup turns on WAL archiving and base backups to S3 (Phase 13c).
	Backup *PgBackupSpec `json:"backup,omitempty"`
	// BackupOff: backups were turned off on purpose, so the recovery
	// storage is not used by default (Phase 29b).
	BackupOff bool `json:"backupOff,omitempty"`
}

func (s *Spec) normalizePostgres() error {
	if s.Memory.Min == 0 {
		s.Memory.Min = defaultPgMemory
	}
	if s.Memory.Max == 0 {
		s.Memory.Max = s.Memory.Min
	}
	if s.Memory.Min < minPgMemoryMiB || s.Memory.Max > maxMemoryMiB || s.Memory.Min > s.Memory.Max {
		return fmt.Errorf("memory must satisfy %d ≤ min ≤ max ≤ %d MiB", minPgMemoryMiB, maxMemoryMiB)
	}
	if s.Replicas.Min < 0 || s.Replicas.Max > maxReplicas || s.Replicas.Min > s.Replicas.Max {
		return fmt.Errorf("replicas must satisfy 0 ≤ min ≤ max ≤ %d", maxReplicas)
	}
	if s.CPU == 0 {
		s.CPU = 0.5
	}
	if s.CPU < 0.05 || s.CPU > 64 {
		return errors.New("cpu must be between 0.05 and 64 cores")
	}
	s.Persistence, s.EvictionPolicy = "", "" // Valkey's
	p := s.Postgres
	if p.MaxConnections == 0 {
		p.MaxConnections = defaultMaxConnections(s.Memory.Min)
	}
	if p.MaxConnections < 20 || p.MaxConnections > 5000 {
		return errors.New("postgres.maxConnections must be between 20 and 5000")
	}
	if p.Backup != nil {
		if err := p.Backup.normalize(); err != nil {
			return err
		}
	}
	if err := s.normalizePgConfig(); err != nil {
		return err
	}
	if s.Autoscaling.CPUTarget == 0 {
		s.Autoscaling.CPUTarget = 60
	}
	if s.Autoscaling.CPUTarget < 5 || s.Autoscaling.CPUTarget > 95 {
		return errors.New("autoscaling.cpuTarget must be between 5 and 95 (%)")
	}
	return nil
}

// defaultMaxConnections leaves memory for shared buffers and work memory:
// about one connection per 8 MiB, between 50 and 500.
func defaultMaxConnections(memMiB int) int { return min(500, max(50, memMiB/8)) }

// PgDatabase is the app database's name: the cluster name as an
// identifier, or the source's for a restored cluster.
func PgDatabase(d store.Database) string {
	if st := parseState(d.State); st.Database != "" {
		return st.Database
	}
	return strings.ReplaceAll(d.Name, "-", "_")
}

// pgTuning derives memory settings from the container size.
func pgTuning(memMiB, maxConn int) map[string]string {
	work := max(4, memMiB/(maxConn*4))
	return map[string]string{
		"shared_buffers":       fmt.Sprintf("%dMB", max(32, memMiB/4)),
		"effective_cache_size": fmt.Sprintf("%dMB", max(64, memMiB*3/4)),
		"work_mem":             fmt.Sprintf("%dMB", work),
		"maintenance_work_mem": fmt.Sprintf("%dMB", max(16, min(2048, memMiB/16))),
		"max_connections":      fmt.Sprint(maxConn),
	}
}

func etcdUser(d store.Database) string { return "pg_" + strings.TrimPrefix(d.ID, "db_") }

// patroniConfig is a member's Patroni configuration (JSON is valid YAML).
func patroniConfig(d store.Database, spec Spec, st State, sec Secrets, mb store.DatabaseMember, etcdHosts []string) []byte {
	self := memberHost(d, mb.Kind, mb.Ordinal)
	var dcs any = json.RawMessage(st.BootstrapDCS)
	if st.BootstrapDCS == "" { // clusters from before §13c2
		dcs = pgDynamicConfig(d, spec, st)
	}
	cfg := map[string]any{
		"scope": d.ID, "namespace": pgNamespace, "name": memberName(mb),
		"restapi": map[string]any{
			"listen": fmt.Sprintf("0.0.0.0:%d", patroniPort), "connect_address": fmt.Sprintf("%s:%d", self, patroniPort),
			"authentication": map[string]string{"username": adminUser, "password": sec.RestPassword},
		},
		"etcd3": map[string]any{"hosts": etcdHosts, "protocol": "http", "username": etcdUser(d), "password": sec.EtcdPassword},
		"bootstrap": map[string]any{
			"dcs":    dcs,
			"initdb": []any{map[string]string{"encoding": "UTF8"}, map[string]string{"locale": "C.UTF-8"}, "data-checksums"},
		},
		"postgresql": map[string]any{
			"listen": fmt.Sprintf("0.0.0.0:%d", PostgresPort), "connect_address": fmt.Sprintf("%s:%d", self, PostgresPort),
			"data_dir": "/data/pgdata", "bin_dir": "/usr/lib/postgresql/" + d.Version + "/bin",
			"parameters": map[string]any{"unix_socket_directories": "/tmp"},
			"authentication": map[string]any{
				"superuser":   map[string]string{"username": pgSuperuser, "password": sec.AdminPassword},
				"replication": map[string]string{"username": pgReplication, "password": sec.ReplicationPassword},
				"rewind":      map[string]string{"username": pgSuperuser, "password": sec.AdminPassword},
			},
			"pg_hba": []string{
				"local all all trust",
				"host replication " + pgReplication + " 0.0.0.0/0 scram-sha-256",
				"host all all 0.0.0.0/0 scram-sha-256",
			},
		},
		"tags": map[string]bool{"nofailover": false, "noloadbalance": false, "clonefrom": true},
	}
	archiveConfig(cfg, spec, st)
	b, _ := json.MarshalIndent(cfg, "", "  ")
	return b
}

// pgTaskSpec is what the agent runs for a PostgreSQL member.
func pgTaskSpec(image string, d store.Database, spec Spec, st State, sec Secrets, mb store.DatabaseMember, etcdHosts, dns, search []string, walg map[string]string) *agentv1.TaskSpec {
	short := memberName(mb)
	ts := &agentv1.TaskSpec{
		TaskId: mb.ID, Image: image, NetworkMode: workload.Network,
		Restart:    agentv1.RestartPolicy_RESTART_POLICY_UNLESS_STOPPED,
		Mounts:     []*agentv1.Mount{{Type: agentv1.Mount_TYPE_VOLUME, Source: Volume(d, mb.Kind, mb.Ordinal), Target: "/data"}},
		DnsServers: dns, DnsSearch: search,
		NetworkAliases: []string{memberHost(d, mb.Kind, mb.Ordinal)},
		Command:        []string{"patroni"},
		Env: map[string]string{
			"PATRONI_CONFIG_B64": base64.StdEncoding.EncodeToString(patroniConfig(d, spec, st, sec, mb, etcdHosts)),
		},
		MemoryLimitBytes: int64(st.LimitMiB) << 20,
	}
	for k, v := range walg {
		ts.Env[k] = v
	}
	memberWeights(ts, spec, st)
	ts.Name = fmt.Sprintf("%s-%s-db-%s-%s", d.Project, d.Environment, d.Name, short)
	if d.Standalone() {
		ts.Name = fmt.Sprintf("db-%s-%s", d.Name, short)
	}
	ts.Labels = map[string]string{
		"syncloud.project": d.Project, "syncloud.environment": d.Environment, "syncloud.service": d.Name,
		"syncloud.service_id": d.ID, "syncloud.database": d.Name, "syncloud.db_member": short,
	}
	return ts
}

// ── probe ───────────────────────────────────────────────────────────────────

// patroniStatus is Patroni's GET /patroni.
type patroniStatus struct {
	State    string `json:"state"`
	Role     string `json:"role"` // primary | replica | standby_leader (master in old versions)
	Timeline int    `json:"timeline"`
	Xlog     struct {
		Location         int64 `json:"location"`
		ReceivedLocation int64 `json:"received_location"`
		ReplayedLocation int64 `json:"replayed_location"`
	} `json:"xlog"`
	Replication []struct {
		Name  string `json:"application_name"`
		State string `json:"state"`
		Sync  string `json:"sync_state"`
	} `json:"replication"`
	Pending  bool           `json:"pending_restart"`
	SystemID string         `json:"database_system_identifier"`
	Tags     map[string]any `json:"tags"`
}

var patroniHTTP = &http.Client{Timeout: 3 * time.Second}

func patroniGet(ctx context.Context, ip string) (patroniStatus, error) {
	var s patroniStatus
	req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://%s/patroni", addr(ip, patroniPort)), nil)
	res, err := patroniHTTP.Do(req)
	if err != nil {
		return s, err
	}
	defer res.Body.Close()
	// Patroni answers 503 on members that are not running yet, with a body.
	err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&s)
	return s, err
}

// replicaStreaming reports whether a running replica is connected to the
// primary. What the replica itself received stays set after its stream
// stops, so that only counts while there is no primary to ask.
func replicaStreaming(primary *patroniStatus, s patroniStatus, name string) bool {
	if s.State != "running" {
		return false
	}
	if primary == nil {
		return s.Xlog.ReceivedLocation > 0
	}
	for _, r := range primary.Replication {
		if r.Name == name && (r.State == "streaming" || r.State == "catchup") {
			return true
		}
	}
	return false
}

// probePostgres asks every member's Patroni for its role and position,
// follows the leader, and creates the app user and database once.
func (m *Manager) probePostgres(ctx context.Context, d store.Database, st State, sec Secrets, members []store.DatabaseMember) {
	m.readPostgres(ctx, d, st, sec, members, askPatroni(ctx, members))
}

func (m *Manager) readPostgres(ctx context.Context, d store.Database, st State, sec Secrets, members []store.DatabaseMember, h heard) {
	// The time for what follows starts after the answers.
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	now := m.now()
	leader, leaderIP := -1, ""
	var leaderLoc int64
	leaderTimeline := 0
	leaderSystem := ""
	var foreign *store.DatabaseMember // a primary of another database system
	status := map[string]patroniStatus{}
	// The last statistics, which the new probe's rates start from.
	previous := map[string]*PGStats{}
	behind := map[string]int64{} // each replica's lag when last seen
	for _, mb := range members {
		if l := m.liveOf(mb.ID); l != nil {
			previous[mb.ID] = l.PG
			if l.Role == "slave" {
				behind[mb.ID] = l.LagBytes
			}
		}
	}
	for _, mb := range members {
		if mb.Kind != KindData || mb.IP == "" || mb.State != store.TaskRunning {
			continue
		}
		l := &Live{At: now}
		s, ok := h.patroni[mb.ID]
		if !ok && h.silent[mb.ID] == nil {
			continue // started since the questions went out
		}
		if err := h.silent[mb.ID]; err != nil {
			l.Error = err.Error()
			m.setLive(mb.ID, l)
			continue
		}
		status[mb.ID] = s
		switch s.Role {
		case "primary", "master":
			// Two may claim it for a moment: the old primary, back and not
			// yet demoted. A promotion starts a newer timeline; on the same
			// one there is nothing to choose by, and the known one stays.
			if s.State == "running" && !foreignCluster(st, s.SystemID) && (leader < 0 || s.Timeline > leaderTimeline ||
				s.Timeline == leaderTimeline && (mb.Ordinal == st.Primary || leader != st.Primary && s.Xlog.Location > leaderLoc)) {
				leader, leaderIP, leaderLoc, leaderSystem = mb.Ordinal, mb.IP, s.Xlog.Location, s.SystemID
				leaderTimeline = s.Timeline
			}
			l.Role = "master"
		default:
			l.Role = "slave"
		}
		if s.State != "running" {
			l.Error = "postgres " + s.State
		}
		if foreignCluster(st, s.SystemID) {
			l.Error = "this is not the database's data (another system identifier)"
			if l.Role == "master" {
				foreign = &mb
			}
		}
		m.setLive(mb.ID, l)
	}
	var primary *patroniStatus
	for _, mb := range members {
		if s, ok := status[mb.ID]; ok && mb.Ordinal == leader {
			primary = &s
		}
	}
	for _, mb := range members {
		s, ok := status[mb.ID]
		if !ok || s.Role == "primary" || s.Role == "master" {
			continue
		}
		l := m.liveOf(mb.ID)
		if l == nil {
			continue
		}
		cp := *l
		cp.LinkUp = replicaStreaming(primary, s, memberName(mb))
		if leaderLoc > 0 {
			cp.LagBytes = max(0, leaderLoc-s.Xlog.ReplayedLocation)
		}
		m.setLive(mb.ID, &cp)
	}
	// The first leader of a new database takes over from nobody.
	if leader >= 0 && leader != st.Primary && !st.Initialized && !st.Bootstrapped {
		st.Primary = leader
		_ = m.st.SetDatabaseState(ctx, d.ID, encode(st))
		m.publish(ctx, d.ID)
		m.changed()
	}
	if leader >= 0 && leader != st.Primary {
		reason := "Patroni elected a new leader"
		for _, mb := range members {
			// Named by the members' numbers, as the event's values are.
			if n := behind[mb.ID]; mb.Ordinal == leader && n > 0 {
				reason += fmt.Sprintf("; when last seen it was %d bytes behind m%d, and writes it never received are discarded when m%d returns", n, st.Primary, st.Primary)
			}
		}
		m.event(ctx, d.ID, "failover", fmt.Sprintf("m%d", st.Primary), fmt.Sprintf("m%d", leader), reason, "patroni")
		st.Primary = leader
		_ = m.st.SetDatabaseState(ctx, d.ID, encode(st))
		m.publish(ctx, d.ID)
		m.changed()
	}
	if leader >= 0 {
		m.finishRebuild(ctx, d.ID, sec, leaderIP)
		m.thaw(ctx, d)
	}
	switch {
	case leader >= 0:
		m.clearDataMissing(d.ID)
	case foreign != nil:
		m.markDataMissing(ctx, d, *foreign, "the primary is a new, empty database system, not this database: restore it from a backup")
	}
	if observeLeader(&st, leader, leaderSystem) {
		_ = m.st.SetDatabaseState(ctx, d.ID, encode(st))
	}
	// Also without a leader: turning failover across regions on during an
	// outage must reach the members left (place.go).
	m.retagMembers(ctx, d, st, sec, members, status)
	if leader >= 0 && !st.Bootstrapped {
		if err := pgBootstrap(ctx, d, sec, leaderIP); err != nil {
			m.log.Warn("create the app user and database", "database", d.Name, "err", err)
			return
		}
		st.Bootstrapped = true
		_ = m.st.SetDatabaseState(ctx, d.ID, encode(st))
		m.event(ctx, d.ID, "created", "", "user "+pgAppUser+", database "+PgDatabase(d), "ready", "operator")
		m.publish(ctx, d.ID)
	}
	if leader >= 0 && st.Bootstrapped {
		m.recordPostgres(ctx, d, sec, members, leader, leaderIP, previous)
	}
	if leader >= 0 && st.Bootstrapped {
		spec, _ := parseSpec(d.Spec)
		spec.ForEngine(d.Engine)
		if err := m.syncPgConfig(ctx, d, spec, &st, sec, leaderIP); err != nil {
			m.log.Warn("apply the PostgreSQL configuration", "database", d.Name, "err", err)
			return
		}
		m.restartPending(d, sec, members, status, leader)
	}
}

// recordPostgres reads the leader's statistics into its live state and the
// metrics history, with each replica's lag.
func (m *Manager) recordPostgres(ctx context.Context, d store.Database, sec Secrets, members []store.DatabaseMember, leader int, leaderIP string, previous map[string]*PGStats) {
	var lines strings.Builder
	for _, mb := range members {
		l := m.liveOf(mb.ID)
		if mb.Kind != KindData || l == nil {
			continue
		}
		if mb.Ordinal != leader {
			if l.Error == "" {
				fmt.Fprintf(&lines, "syncloud_db_replication_lag_bytes{%s} %d\n", labelsFor(d, mb.ID, members), l.LagBytes)
			}
			continue
		}
		s, err := m.pgStats(ctx, d, leaderIP, sec, previous[mb.ID])
		if err != nil {
			m.log.Debug("database statistics", "database", d.Name, "err", err)
			continue
		}
		cp := *l
		cp.PG = s
		m.setLive(mb.ID, &cp)
		writePGSamples(&lines, d, mb, s)
	}
	if m.Metrics != nil && lines.Len() > 0 {
		if err := m.Metrics.Import(ctx, lines.String()); err != nil {
			m.log.Debug("database metrics", "err", err)
		}
	}
}

// pgConnect opens an admin connection to a member.
func pgConnect(ctx context.Context, ip string, sec Secrets, database string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return nil, err
	}
	cfg.Host, cfg.Port, cfg.User, cfg.Password, cfg.Database = ip, PostgresPort, pgSuperuser, sec.AdminPassword, database
	cfg.ConnectTimeout = 3 * time.Second
	return pgx.ConnectConfig(ctx, cfg)
}

// quoteLiteral quotes s as an SQL string literal.
func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// pgBootstrap creates the app role and its database on a new cluster.
func pgBootstrap(ctx context.Context, d store.Database, sec Secrets, leaderIP string) error {
	c, err := pgConnect(ctx, leaderIP, sec, "postgres")
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	var n int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_roles WHERE rolname = $1`, pgAppUser).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := c.Exec(ctx, `CREATE ROLE `+pgx.Identifier{pgAppUser}.Sanitize()+` LOGIN PASSWORD `+quoteLiteral(sec.Password)); err != nil {
			return err
		}
	}
	// Like the master user of a hosted database: it creates databases and
	// roles, and reads settings and statistics (pg_stat_statements for every
	// role); still not a superuser.
	if _, err := c.Exec(ctx, `ALTER ROLE `+pgx.Identifier{pgAppUser}.Sanitize()+` CREATEDB CREATEROLE`); err != nil {
		return err
	}
	if _, err := c.Exec(ctx, `GRANT pg_monitor TO `+pgx.Identifier{pgAppUser}.Sanitize()); err != nil {
		return err
	}
	db := PgDatabase(d)
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_database WHERE datname = $1`, db).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := c.Exec(ctx, `CREATE DATABASE `+pgx.Identifier{db}.Sanitize()+` OWNER `+pgx.Identifier{pgAppUser}.Sanitize()); err != nil {
			return err
		}
	} else if r := parseState(d.State).Restore; r != nil && r.External {
		// Data from another server: its app database becomes the app user's.
		return adoptDatabase(ctx, leaderIP, sec, db)
	}
	return nil
}

// pgSwitchover asks the leader's Patroni to hand over to a replica: the
// candidate, or the best one ("").
func (m *Manager) pgSwitchover(ctx context.Context, d store.Database, sec Secrets, candidate string) error {
	st := parseState(d.State)
	members, err := m.st.DatabaseMembers(ctx, d.ID)
	if err != nil {
		return err
	}
	for _, mb := range members {
		if mb.Kind != KindData || mb.Ordinal != st.Primary || mb.IP == "" {
			continue
		}
		ask := map[string]string{"leader": memberName(mb)}
		if candidate != "" {
			ask["candidate"] = candidate
		}
		body, _ := json.Marshal(ask)
		req, _ := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://%s/switchover", addr(mb.IP, patroniPort)), bytes.NewReader(body))
		req.SetBasicAuth(adminUser, sec.RestPassword)
		req.Header.Set("Content-Type", "application/json")
		res, err := (&http.Client{Timeout: 40 * time.Second}).Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("switchover: %s", strings.TrimSpace(string(msg)))
		}
		return nil
	}
	return errors.New("the leader is not running")
}

// pgHealth judges a PostgreSQL cluster: down without a leader, degraded
// while a member or replica stream is missing.
func pgHealth(d store.Database, st State, members []Member, created time.Time) string {
	data, running, streaming, leader := 0, 0, 0, false
	for _, x := range members {
		data++
		if x.State == store.TaskRunning {
			running++
		}
		switch x.Role {
		case "primary":
			leader = true
		case "replica":
			if x.LinkUp {
				streaming++
			}
		}
	}
	switch {
	case d.Deleting:
		return "deleting"
	case data == 0 || (!leader && time.Since(created) < 5*time.Minute && !st.Bootstrapped):
		return "starting"
	case !leader && running > 0 && !st.Bootstrapped:
		return "starting"
	case !leader:
		return "down"
	case running < 1+st.Replicas || streaming < st.Replicas || !st.Bootstrapped:
		return "degraded"
	}
	return "healthy"
}
