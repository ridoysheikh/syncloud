package dbs

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Recovering a PostgreSQL database in place (Phase 29c): the same record,
// name, hosts and passwords. Where a member still has its data, that member
// leads again; where none does, the database is rebuilt from the newest
// generation of its archive into a new one.

// RebuildState is a rebuild from the archive.
type RebuildState struct {
	// Source is the archive rebuilt from. It stays in the members' settings,
	// so that finishing restarts nothing.
	Source RestoreState `json:"source"`
	Since  time.Time    `json:"since"`
	// Target is the moment a person chose; nil: the latest.
	Target *time.Time `json:"target,omitempty"`
	// Done: a primary of this database runs again; from then on it never
	// initialises or restores by itself.
	Done        bool       `json:"done,omitempty"`
	RecoveredTo *time.Time `json:"recoveredTo,omitempty"`
	// RecoveredLSN is the last write position replayed from the archive.
	RecoveredLSN string `json:"recoveredLsn,omitempty"`
}

func (r rebuildRecord) rebuilding() bool { return r.Rebuild != nil && !r.Rebuild.Done }

// RecoveryDatabase is a database as a recovery sees it.
type RecoveryDatabase struct {
	ID, Name, Engine, EnvironmentID string
	// Hosts are the names apps reach it by.
	Hosts []string
	// BackedUp: it is backed up, so a recovered one must be again.
	BackedUp bool
}

// RecoveryList lists the databases to recover.
func (m *Manager) RecoveryList(ctx context.Context) ([]RecoveryDatabase, error) {
	all, err := m.st.ListDatabases(ctx)
	if err != nil {
		return nil, err
	}
	var out []RecoveryDatabase
	for _, d := range all {
		if d.Deleting {
			continue
		}
		spec, err := parseSpec(d.Spec)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.Name, err)
		}
		spec.ForEngine(d.Engine)
		r := RecoveryDatabase{ID: d.ID, Name: d.Name, Engine: d.Engine, EnvironmentID: d.EnvironmentID, Hosts: []string{Host(d), ReadHost(d)}}
		if d.Engine == EnginePostgres {
			r.BackedUp = spec.Postgres != nil && spec.Postgres.Backup != nil
		} else {
			_, storage := m.snapshotStorage(d)
			r.BackedUp = storage && spec.Persistence != "none"
		}
		out = append(out, r)
	}
	return out, nil
}

// BackupNow starts a backup of a database; one already running counts.
func (m *Manager) BackupNow(ctx context.Context, id string) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	if d.Engine == EnginePostgres {
		if runs, err := m.st.DatabaseBackups(ctx, id, 1); err == nil && len(runs) > 0 && runs[0].State == "running" {
			return nil
		}
		_, err := m.StartBackup(ctx, d)
		return err
	}
	go func() {
		if _, err := m.TakeSnapshot(context.WithoutCancel(ctx), d); err != nil && err != error(errSnapshotBusy) {
			m.log.Warn("snapshot after the recovery", "database", d.Name, "err", err)
		}
	}()
	return nil
}

// EtcdReady reports whether the platform etcd answers, or is not needed.
func (m *Manager) EtcdReady(ctx context.Context) bool {
	return !m.needsEtcd(ctx) || m.etcdHealthy()
}

// NodeReport is what the nodes say after a loss.
type NodeReport struct {
	// Connected nodes; Gone ones will not come back.
	Connected, Gone map[string]bool
	// All the cluster's nodes.
	All []string
	// Volumes are the data volumes of the nodes that listed them.
	Volumes map[string]map[string]bool
}

// What to do with a database.
const (
	ActionNone     = "none"     // its primary has the data: let it run
	ActionFailover = "failover" // a replica has it: that one leads
	ActionRestore  = "restore"  // nobody has it: rebuild from the archive
	ActionWait     = "wait"     // a node that may have it has not reported
)

// Plan is the decision for one database.
type Plan struct {
	Action string
	// Primary is the ordinal to lead (failover).
	Primary int
	// Waiting are the nodes waited for.
	Waiting []string
	// Absent are the servers decided without, with the volumes on them that
	// may hold newer data.
	Absent []string
}

// PlanRecovery decides from what survived. A database is restored only when
// no member has its data.
func (m *Manager) PlanRecovery(ctx context.Context, id string, nodes NodeReport) (Plan, error) {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return Plan{}, err
	}
	members, err := m.st.DatabaseMembers(ctx, id)
	if err != nil {
		return Plan{}, err
	}
	st := parseState(d.State)
	missing := m.dataMissing(id) // what the volumes hold is not the data
	var survivors []int
	var waiting, absent []string
	primaryAwaited := false
	slices.SortFunc(members, func(a, b store.DatabaseMember) int { return a.Ordinal - b.Ordinal })
	for _, mb := range members {
		if mb.Kind != KindData {
			continue
		}
		vols, listed := nodes.Volumes[mb.NodeID]
		if !nodes.Connected[mb.NodeID] {
			name := m.nodeName(mb.NodeID)
			if name == "" {
				name = mb.NodeID
			}
			absent = append(absent, name+" (volume "+Volume(d, mb.Kind, mb.Ordinal)+")")
		}
		switch {
		case nodes.Connected[mb.NodeID]:
			// A node that cannot list its volumes may well have the data.
			if !missing && (!listed || vols[Volume(d, mb.Kind, mb.Ordinal)]) {
				survivors = append(survivors, mb.Ordinal)
			}
		case !nodes.Gone[mb.NodeID]:
			waiting = append(waiting, m.nodeName(mb.NodeID))
			primaryAwaited = primaryAwaited || mb.Ordinal == st.Primary
		}
	}
	switch {
	case slices.Contains(survivors, st.Primary):
		return Plan{Action: ActionNone, Primary: st.Primary}, nil
	case primaryAwaited:
		// It may be ahead of any replica: wait for it.
		return Plan{Action: ActionWait, Waiting: waiting}, nil
	case len(survivors) > 0:
		return Plan{Action: ActionFailover, Primary: survivors[0], Absent: absent}, nil
	case len(waiting) > 0:
		return Plan{Action: ActionWait, Waiting: waiting}, nil
	}
	return Plan{Action: ActionRestore, Absent: absent}, nil
}

// dropLostMembers forgets the data members on nodes that are not connected,
// keeping keep. Their volumes are left as they are: a node that returns
// still has them. New members are placed in their stead.
func (m *Manager) dropLostMembers(ctx context.Context, members []store.DatabaseMember, keep int) (remaining []store.DatabaseMember, err error) {
	for _, mb := range members {
		if mb.Kind == KindData && mb.Ordinal != keep && !m.connected(mb.NodeID) {
			// Its container is stopped when its server returns, so it cannot
			// join the cluster again; no volume is named, so its data stays.
			if err := m.st.AddDatabaseOrphan(ctx, store.DatabaseOrphan{TaskID: mb.ID, NodeID: mb.NodeID, CreatedAt: m.now().UTC()}); err != nil {
				return nil, err
			}
			if err := m.st.DeleteDatabaseMember(ctx, mb.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			continue
		}
		remaining = append(remaining, mb)
	}
	return remaining, nil
}

// UseSurvivor makes the member that still has the data the primary.
func (m *Manager) UseSurvivor(ctx context.Context, id string, ordinal int) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	members, err := m.st.DatabaseMembers(ctx, id)
	if err != nil {
		return err
	}
	if _, err := m.dropLostMembers(ctx, members, ordinal); err != nil {
		return err
	}
	if err := m.KeepData(ctx, id); err != nil {
		return err
	}
	st := parseState(d.State)
	if st.Primary != ordinal {
		m.event(ctx, id, "failover", fmt.Sprintf("m%d", st.Primary), fmt.Sprintf("m%d", ordinal), "the member that kept the data after the loss", "syncloud")
		st.Primary = ordinal
		return m.st.SetDatabaseState(ctx, id, encode(st))
	}
	return nil
}

// startOver readies a database that lost its data: members on nodes that are
// not there are forgotten, and the primary is one that is left.
func (m *Manager) startOver(ctx context.Context, d store.Database, st State) ([]store.DatabaseMember, error) {
	members, err := m.st.DatabaseMembers(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	remaining, err := m.dropLostMembers(ctx, members, -1)
	if err != nil {
		return nil, err
	}
	primary := -1
	for _, mb := range remaining {
		if mb.Kind == KindData && (primary < 0 || mb.Ordinal == st.Primary) {
			primary = mb.Ordinal
		}
	}
	st.Primary = max(primary, 0)
	return remaining, m.st.SetDatabaseState(ctx, d.ID, encode(st))
}

// RebuildValkey loads a Valkey database that lost its data with its own
// newest snapshot, for the recovery begun at since. A cache has nothing to
// load. Asked again, it tries the same snapshot again; once loaded, it is
// never loaded over what the database holds by then.
func (m *Manager) RebuildValkey(ctx context.Context, id string, since time.Time) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	spec, err := parseSpec(d.Spec)
	if err != nil {
		return err
	}
	spec.ForEngine(d.Engine)
	if d.Engine != EngineValkey {
		return ErrInvalid{errors.New(d.Name + " is not a Valkey database")}
	}
	if r := parseSnapRecord(d.Snapshots).Restore; r != nil && r.Own && !r.Since.Before(since) {
		if r.Done || r.Tries < restoreTries {
			return nil
		}
		return m.updateSnapRecord(ctx, id, func(r *snapRecord) {
			if r.Restore != nil {
				r.Restore.Tries, r.Restore.TriedAt, r.Restore.Error = 0, nil, ""
			}
		})
	}
	var snapshot *SnapshotRestoreState
	var key string
	if spec.Persistence != "none" {
		loc, ok := m.snapshotLocation(d)
		sec, err := m.secrets(d)
		if err != nil {
			return err
		}
		if !ok || sec.SnapshotKey == "" {
			return fmt.Errorf("%s: %w: it has no snapshot", d.Name, backup.ErrNothingToRestore)
		}
		cl, err := m.storageClient(ctx, loc)
		if err != nil {
			return err
		}
		lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		all, err := listSnapshots(lctx, cl, loc)
		if err != nil {
			return fmt.Errorf("%s: list the snapshots: %w", d.Name, err)
		}
		if len(all) == 0 {
			return fmt.Errorf("%s: %w: it has no snapshot", d.Name, backup.ErrNothingToRestore)
		}
		snapshot = &SnapshotRestoreState{Source: d.Name, Endpoint: loc.EndpointID, Bucket: loc.Bucket, Prefix: loc.Prefix,
			Name: all[0].Name, Own: true, Since: since}
		key = sec.SnapshotKey
		sec.RestoreSnapshotKey = key
		if err := m.st.SetDatabaseSecrets(ctx, id, m.box.Seal([]byte(encode(sec)), aad(id))); err != nil {
			return err
		}
		if err := m.updateSnapRecord(ctx, id, func(r *snapRecord) { r.Restore = snapshot }); err != nil {
			return err
		}
	}
	if _, err := m.startOver(ctx, d, parseState(d.State)); err != nil {
		return err
	}
	m.Enqueue(id)
	return nil
}

// KeepData settles a database whose data survived: a rebuild an earlier
// recovery left unfinished must never run on an empty member beside it.
func (m *Manager) KeepData(ctx context.Context, id string) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	r := parseRebuild(d.Rebuild)
	if !r.rebuilding() {
		return nil
	}
	r.Rebuild.Done = true
	return m.st.SetDatabaseRebuild(ctx, id, encode(r))
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// rebuildSource picks the newest generation with a base backup that serves
// the target, and returns the generation the rebuild writes to.
func (m *Manager) rebuildSource(ctx context.Context, d store.Database, b *PgBackupSpec, target *time.Time) (RestoreState, int, error) {
	base := backupPrefix(d, b)
	all, _, err := m.generations(ctx, b.Endpoint, b.Bucket, base)
	if err != nil {
		return RestoreState{}, 0, err
	}
	next := max(parseRebuild(d.Rebuild).Gen, 1)
	for _, g := range all {
		next = max(next, g)
	}
	next++
	for _, g := range slices.Backward(all) {
		prefix := archivePrefix(base, g)
		backups, _, err := m.listBackups(ctx, b.Endpoint, b.Bucket, prefix)
		if err != nil {
			return RestoreState{}, 0, err
		}
		for _, bb := range backups { // newest first
			if target == nil || !bb.FinishTime.After(*target) {
				return RestoreState{Source: d.ID, SourceName: d.Name, Endpoint: b.Endpoint, Bucket: b.Bucket,
					Prefix: prefix, Backup: bb.Name, TargetTime: target}, next, nil
			}
		}
	}
	if target != nil {
		return RestoreState{}, 0, errors.New("no base backup finished before that moment")
	}
	return RestoreState{}, 0, fmt.Errorf("%w: there is no base backup in its archive", backup.ErrNothingToRestore)
}

// StartRebuild sets a database that lost its data to be rebuilt from its
// archive, up to target (nil: the latest), for the recovery begun at since.
// Calling it again for the same target carries on with the same rebuild, or
// leaves a finished one be. A rebuild an earlier recovery left behind is
// abandoned: its generation may already hold another server's history.
func (m *Manager) StartRebuild(ctx context.Context, id string, since time.Time, target *time.Time) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	spec, err := parseSpec(d.Spec)
	if err != nil {
		return err
	}
	if d.Engine != EnginePostgres || spec.Postgres == nil || spec.Postgres.Backup == nil {
		return fmt.Errorf("%s: %w: no backups were set up", d.Name, backup.ErrNothingToRestore)
	}
	if r := parseRebuild(d.Rebuild).Rebuild; r != nil && !r.Since.Before(since) && sameTime(r.Target, target) {
		if !r.Done {
			m.clearDataMissing(id) // try again with what is set up
		}
		return nil
	}
	b := spec.Postgres.Backup
	sec, err := m.secrets(d)
	if err != nil {
		return err
	}
	source, gen, err := m.rebuildSource(ctx, d, b, target)
	if err != nil {
		return fmt.Errorf("%s: %w", d.Name, err)
	}
	// An etcd that survived in part still names the old cluster, and Patroni
	// would wait for its leader instead of restoring.
	if !m.etcdHealthy() {
		return errors.New("the platform etcd is not ready yet")
	}
	prefix := pgNamespace + d.ID + "/"
	end := prefix[:len(prefix)-1] + string(prefix[len(prefix)-1]+1)
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	if err := m.etcdCall(ctx, "kv/deleterange", map[string]string{"key": b64(prefix), "range_end": b64(end)}, nil); err != nil && !strings.Contains(err.Error(), "not found") {
		return fmt.Errorf("clear the old cluster from etcd: %w", err)
	}
	// What is rebuilt from stays reachable, also after the database is gone.
	old := *b
	old.Prefix = source.Prefix
	if err := m.addKept(ctx, d, store.KeptArchive{EndpointID: old.Endpoint, Bucket: old.Bucket, Prefix: old.Prefix, AppDB: PgDatabase(d)}, sec.WalgKey); err != nil {
		return err
	}
	st := parseState(d.State)
	st.DCSHash = "" // the settings are applied again
	remaining, err := m.startOver(ctx, d, st)
	if err != nil {
		return err
	}
	record := rebuildRecord{Gen: gen, Rebuild: &RebuildState{Source: source, Since: m.now().UTC().Truncate(time.Second), Target: target}}
	if err := m.st.SetDatabaseRebuild(ctx, id, encode(record)); err != nil {
		return err
	}
	for _, mb := range remaining {
		mb.SpecHash = ""
		if err := m.st.UpdateDatabaseMember(ctx, mb, m.now().UTC()); err != nil {
			return err
		}
	}
	m.clearDataMissing(id)
	to := "the end of the archive"
	if target != nil {
		to = target.Format(time.RFC3339)
	}
	m.event(ctx, id, "restore", source.Prefix, d.Name, "rebuilding from backup "+source.Backup+" to "+to, "syncloud")
	m.Enqueue(id)
	return nil
}

// finishRebuild records that a primary of the database runs again.
func (m *Manager) finishRebuild(ctx context.Context, id string, sec Secrets, leaderIP string) {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return
	}
	r := parseRebuild(d.Rebuild)
	if !r.rebuilding() {
		return
	}
	r.Rebuild.Done = true
	// The moment of the newest change replayed (best effort).
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if c, err := pgConnect(qctx, leaderIP, sec, "postgres"); err == nil {
		var at *time.Time
		if c.QueryRow(qctx, "SELECT pg_last_xact_replay_timestamp()").Scan(&at) == nil {
			r.Rebuild.RecoveredTo = at
		}
		var lsn *string
		if c.QueryRow(qctx, "SELECT pg_last_wal_replay_lsn()::text").Scan(&lsn) == nil && lsn != nil {
			r.Rebuild.RecoveredLSN = *lsn
		}
		_ = c.Close(qctx)
	}
	if err := m.st.SetDatabaseRebuild(ctx, id, encode(r)); err != nil {
		m.log.Warn("record the rebuilt database", "database", d.Name, "err", err)
		return
	}
	m.event(ctx, id, "restore", "", d.Name, "rebuilt: the primary is running", "syncloud")
}

// Rebuilt reports how a recovered database is doing: whether its primary
// runs again, and whether a backup begun since since has succeeded. An error
// means bringing it back keeps failing.
func (m *Manager) Rebuilt(ctx context.Context, id string, since time.Time) (healthy, backedUp bool, recoveredTo *time.Time, err error) {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return false, false, nil, err
	}
	if d.Engine == EngineValkey {
		return m.rebuiltValkey(ctx, d, since)
	}
	if m.dataMissing(id) {
		return false, false, nil, fmt.Errorf("%s: the data could not be brought back (see the database's logs)", d.Name)
	}
	members, err := m.st.DatabaseMembers(ctx, id)
	if err != nil {
		return false, false, nil, err
	}
	r := parseRebuild(d.Rebuild)
	if r.Rebuild != nil {
		recoveredTo = r.Rebuild.RecoveredTo
	}
	healthy = !r.rebuilding() && m.pgHasLeader(members)
	runs, err := m.st.DatabaseBackups(ctx, id, 10)
	if err != nil {
		return healthy, false, recoveredTo, err
	}
	backedUp = slices.ContainsFunc(runs, func(x store.DatabaseBackup) bool { return x.State == "ok" && !x.StartedAt.Before(since) })
	return healthy, backedUp, recoveredTo, nil
}

func (m *Manager) rebuiltValkey(ctx context.Context, d store.Database, since time.Time) (healthy, backedUp bool, recoveredTo *time.Time, err error) {
	spec, err := parseSpec(d.Spec)
	if err != nil {
		return false, false, nil, err
	}
	spec.ForEngine(d.Engine)
	record := parseSnapRecord(d.Snapshots)
	loading := false
	if r := record.Restore; r != nil && r.Own && !r.Since.Before(since) {
		if !r.Done && r.Tries >= restoreTries {
			return false, false, nil, fmt.Errorf("%s: the snapshot %s could not be loaded: %s", d.Name, r.Name, r.Error)
		}
		loading = !r.Done
		if at, perr := time.Parse("snap-20060102T150405Z.svk", r.Name); perr == nil {
			recoveredTo = &at
		}
	}
	if !loading {
		_, cerr := m.primaryClient(ctx, d)
		healthy = cerr == nil
	}
	backedUp = spec.Persistence == "none" || (!loading && record.At != nil && !record.At.Before(since))
	return healthy, backedUp, recoveredTo, nil
}

// ResetLostEtcd starts the platform etcd anew when, after a loss, the quorum
// of its members cannot come back: etcd holds only what is made again (the
// databases' leader records and users), and no PostgreSQL database can be
// recovered without it. Members made since the recovery began are left to
// start. It reports whether it removed the members.
func (m *Manager) ResetLostEtcd(ctx context.Context, nodes NodeReport, since time.Time) (bool, error) {
	if m.etcdHealthy() || len(nodes.Connected) == 0 {
		return false, nil
	}
	members, err := m.st.EtcdMembers(ctx)
	if err != nil || len(members) == 0 {
		return false, err
	}
	possible := 0 // members that have their data, or may still bring it
	for _, mb := range members {
		if !mb.CreatedAt.Before(since) {
			return false, nil
		}
		vols, listed := nodes.Volumes[mb.NodeID]
		switch {
		case nodes.Connected[mb.NodeID]:
			if !listed || vols[etcdVolume(mb.Ordinal)] {
				possible++
			}
		case !nodes.Gone[mb.NodeID]:
			possible++
		}
	}
	if possible >= len(members)/2+1 {
		return false, nil
	}
	m.log.Warn("the platform etcd cannot come back; starting a new one", "members", len(members), "usable", possible)
	for _, mb := range members {
		m.etcdDrop(ctx, mb)
	}
	return true, nil
}
