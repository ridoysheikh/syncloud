package dbs

import (
	"context"
	"time"

	"github.com/ridoysheikh/syncloud/internal/dr"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// PostgreSQL is backed up to the recovery storage by default (Phase 29b):
// new databases from creation, existing ones one at a time.

// recoveryBackup is the default backup of a database in the recovery
// storage; false when there is none.
func (m *Manager) recoveryBackup(d store.Database) (*PgBackupSpec, bool) {
	if m.Recovery == nil {
		return nil, false
	}
	s, ok := m.Recovery()
	if !ok {
		return nil, false
	}
	b := &PgBackupSpec{Endpoint: s.EndpointID, Bucket: s.Bucket, Prefix: s.Path("syncloud-pg", d.ID)}
	if err := b.normalize(); err != nil {
		m.log.Warn("default backup", "database", d.Name, "err", err)
		return nil, false
	}
	return b, true
}

// protectByDefault gives a new database the default backup unless it has
// one or was asked for none.
func (m *Manager) protectByDefault(d store.Database, spec *Spec) {
	if spec.Postgres == nil || spec.Postgres.Backup != nil || spec.Postgres.BackupOff {
		return
	}
	if b, ok := m.recoveryBackup(d); ok {
		spec.Postgres.Backup = b
	}
}

// placeRestoredArchive puts a restored database's archive in its folder of
// the recovery storage when that is the bucket it archives to and no folder
// was chosen.
func (m *Manager) placeRestoredArchive(d store.Database, spec *Spec) {
	if spec.Postgres == nil || spec.Postgres.Backup == nil || spec.Postgres.Backup.Prefix != "" {
		return
	}
	b := spec.Postgres.Backup
	if r, ok := m.recoveryBackup(d); ok && b.Endpoint == r.Endpoint && b.Bucket == r.Bucket {
		b.Prefix = r.Prefix
	}
}

// Unprotected lists the PostgreSQL databases that have neither backups nor
// an opt-out while recovery storage exists, once they are established.
func (m *Manager) Unprotected(ctx context.Context) []store.Database {
	if _, ok := m.recoveryBackup(store.Database{}); !ok {
		return nil
	}
	dbs, err := m.st.ListDatabases(ctx)
	if err != nil {
		return nil
	}
	var out []store.Database
	for _, d := range dbs {
		if d.Engine != EnginePostgres || d.Deleting || !parseState(d.State).Bootstrapped {
			continue
		}
		s, err := parseSpec(d.Spec)
		if err != nil || s.Postgres == nil || s.Postgres.Backup != nil || s.Postgres.BackupOff {
			continue
		}
		out = append(out, d)
	}
	return out
}

// Protect turns on backups to the recovery storage. The members restart one
// at a time, with a switchover when there is a replica.
func (m *Manager) Protect(ctx context.Context, id string) error {
	err := m.protect(ctx, id)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.protectErr[id] = err.Error() // shown on the protection page
	} else {
		delete(m.protectErr, id)
	}
	return err
}

func (m *Manager) protect(ctx context.Context, id string) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	b, ok := m.recoveryBackup(d)
	if !ok {
		return ErrInvalid{errNoRecovery}
	}
	s, err := parseSpec(d.Spec)
	if err != nil {
		return err
	}
	s.ForEngine(d.Engine)
	s.Postgres.Backup = b
	if _, err := m.Update(ctx, id, s, "syncloud"); err != nil {
		return err
	}
	m.event(ctx, id, "backup", "", "on", "backed up to the recovery storage by default", "syncloud")
	return nil
}

// Rolling reports whether any database is changing: a member is not running
// Rolling reports whether a database is changing: a member starting on a
// connected node, or a rollout under way. A member that is stuck (failed, or
// waiting for a node that is gone) does not count, nor does its database's
// rollout: it would hold back every other database for good.
func (m *Manager) Rolling(ctx context.Context) bool {
	members, err := m.st.AllDatabaseMembers(ctx)
	if err != nil {
		return true
	}
	stuck := map[string]bool{}
	for _, mb := range members {
		switch {
		case mb.State == store.TaskRunning:
		case (mb.State == store.TaskPending || mb.State == store.TaskPulling || mb.State == store.TaskStarting) && m.connected(mb.NodeID):
			return true
		default:
			stuck[mb.DatabaseID] = true
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, r := range m.rolling {
		if r && !stuck[id] {
			return true
		}
	}
	return false
}

// UnprotectedIDs is Unprotected by ID (for the dr loop).
func (m *Manager) UnprotectedIDs(ctx context.Context) []string {
	var out []string
	for _, d := range m.Unprotected(ctx) {
		out = append(out, d.ID)
	}
	return out
}

// ProtectionItems says, for every database, whether its data is backed up.
func (m *Manager) ProtectionItems(ctx context.Context) []dr.Item {
	dbs, err := m.st.ListDatabases(ctx)
	if err != nil {
		return nil
	}
	now := m.now()
	var out []dr.Item
	for _, d := range dbs {
		if d.Deleting {
			continue
		}
		spec, err := parseSpec(d.Spec)
		if err != nil {
			continue
		}
		spec.ForEngine(d.Engine)
		it := dr.Item{Kind: d.Engine, ID: d.ID, Name: d.Name, State: dr.StateAtRisk}
		if d.Project != "" {
			it.Owner = d.Project + "/" + d.Environment
		}
		switch d.Engine {
		case EnginePostgres:
			m.pgProtection(ctx, d, spec, now, &it)
		case EngineValkey:
			valkeyProtection(m, d, spec, now, &it)
		}
		out = append(out, it)
	}
	return out
}

func (m *Manager) pgProtection(ctx context.Context, d store.Database, spec Spec, now time.Time, it *dr.Item) {
	b := spec.Postgres.Backup
	switch {
	case spec.Postgres.BackupOff:
		it.Reason = "backups are turned off for this database"
		return
	case b == nil:
		m.mu.Lock()
		failed := m.protectErr[d.ID]
		m.mu.Unlock()
		switch _, ok := m.recoveryBackup(d); {
		case !ok:
			it.Reason = "no backups: set up the recovery storage under Settings → Backups"
		case failed != "":
			it.Reason = "turning backups on failed (tried again every hour): " + failed
		case !parseState(d.State).Bootstrapped:
			it.Reason = "no backups yet: they turn on once the database is ready"
		default:
			it.Reason = "no backups yet: they turn on by themselves, one database at a time"
		}
		return
	}
	it.Location = "s3://" + b.Bucket + "/" + liveArchive(d, b)
	runs, _ := m.st.DatabaseBackups(ctx, d.ID, 10)
	var lastErr string
	for _, r := range runs {
		if r.State == "ok" {
			t := r.StartedAt
			if r.FinishedAt != nil {
				t = *r.FinishedAt
			}
			it.LastBackup = &t
			break
		}
		if r.State == "failed" && lastErr == "" {
			lastErr = r.Error
		}
	}
	if it.LastBackup != nil && now.Sub(*it.LastBackup) <= 2*time.Duration(b.EveryHours)*time.Hour+time.Hour {
		it.State = dr.StateProtected
		return
	}
	it.Reason = "no recent base backup"
	if lastErr != "" {
		it.Reason += ": " + lastErr
	}
}

func valkeyProtection(m *Manager, d store.Database, spec Spec, now time.Time, it *dr.Item) {
	if spec.Persistence == "none" {
		it.State, it.Reason = dr.StateNotNeeded, "memory only (a cache): nothing to back up"
		return
	}
	settings := spec.snapshots()
	if settings.Off {
		it.Reason = "backups are turned off for this database"
		return
	}
	s, ok := m.snapshotStorage(d)
	if !ok {
		it.Reason = "no recovery storage"
		return
	}
	it.Location = "s3://" + s.Bucket + "/" + s.Prefix
	r := parseSnapRecord(d.Snapshots)
	it.LastBackup = r.At
	switch {
	case r.stale(s):
		it.Reason = "no snapshot in the current storage yet"
	case r.At != nil && now.Sub(*r.sure()) <= 2*time.Duration(settings.EveryHours)*time.Hour+time.Hour:
		it.State = dr.StateProtected
		return
	default:
		it.Reason = "no recent snapshot"
	}
	if x := r.Restore; x != nil && !x.Done && x.Tries >= restoreTries {
		it.Reason += "; none is taken because restoring it from a snapshot failed: " + x.Error
	}
	if r.Error != "" {
		it.Reason += ": " + r.Error
	}
}
