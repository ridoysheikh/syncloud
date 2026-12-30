package dbs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func pgWithBackup(prefix string) Spec {
	return Spec{Postgres: &PostgresSpec{Backup: &PgBackupSpec{Endpoint: "s3", Bucket: "pg-backups", Prefix: prefix}}}
}

// Turning backups off, or moving them, leaves an archive behind: its key is
// kept, and shown once the database is deleted.
func TestFormerArchivesAreKept(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	for _, change := range []func(*Spec){
		func(s *Spec) { s.Postgres.Backup.Prefix = "moved/here" },
		func(s *Spec) { s.Postgres.Backup = nil },
	} {
		s := storedSpec(t, f.m, f.d.ID)
		change(&s)
		if _, err := f.m.Update(ctx, f.d.ID, s, "test"); err != nil {
			t.Fatal(err)
		}
	}
	if kept, _ := f.m.KeptArchives(ctx); len(kept) != 0 {
		t.Fatalf("a database that exists is listed: %+v", kept)
	}
	if err := f.m.Delete(ctx, f.d.ID); err != nil {
		t.Fatal(err)
	}
	f.m.reconcile(ctx, f.d.ID)
	kept, err := f.m.KeptArchives(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, k := range kept {
		got[k.Prefix] = true
		if key, err := f.m.keptKey(ctx, k.ID); err != nil || key != f.sec.WalgKey {
			t.Errorf("key of %s: %q %v", k.Prefix, key, err)
		}
		if !k.DeletedAt.Equal(f.now) {
			t.Errorf("%s deleted at %v", k.Prefix, k.DeletedAt)
		}
	}
	if len(kept) != 2 || !got["moved/here"] || !got["syncloud-pg/"+f.d.ID] {
		t.Errorf("kept: %+v", kept)
	}
	if by := f.m.EndpointInUse(ctx, "s3"); !strings.Contains(by, "orders") {
		t.Errorf("the connection of a kept backup can be deleted: %q", by)
	}
	if by := f.m.EndpointInUse(ctx, "other"); by != "" {
		t.Errorf("another connection is blocked: %q", by)
	}
}

// Snapshots taken before the recovery storage changed stay reachable after
// the database is deleted.
func TestFormerSnapshotStorageIsKept(t *testing.T) {
	ctx := context.Background()
	m, now := testManager(t, true)
	withRecovery(m)
	kv, err := m.Create(ctx, CreateRequest{Name: "kv", Engine: EngineValkey, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	sec, _ := m.secrets(mustDB(t, m, kv.ID))
	sec.SnapshotKey = newWalgKey()
	setSecrets(t, m, kv.ID, sec)
	old := kvStorage(t, m, kv.ID)
	m.recordSnapshot(ctx, kv.ID, old, now, "", 0, nil)
	moved := backup.Storage{EndpointID: "s3e_new", Bucket: "other", Prefix: "x"}
	m.recordSnapshot(ctx, kv.ID, moved, now, "", 0, nil)
	if err := m.Delete(ctx, kv.ID); err != nil {
		t.Fatal(err)
	}
	m.reconcile(ctx, kv.ID)
	kept, _ := m.KeptArchives(ctx)
	got := map[string]bool{}
	for _, k := range kept {
		got[k.Endpoint] = true
	}
	if len(kept) != 2 || !got["s3e_rec"] || !got["s3e_new"] {
		t.Errorf("kept: %+v", kept)
	}
}

// A restored database archives under the recovery storage's folder when that
// is where it archives.
func TestRestoredDatabaseArchivesInRecoveryFolder(t *testing.T) {
	m, _ := testManager(t, true)
	withRecovery(m)
	m.S3 = func(context.Context, string) (S3Access, error) { return S3Access{URL: "http://127.0.0.1:1"}, nil }
	d := store.Database{ID: "db_new", Engine: EnginePostgres}
	for name, c := range map[string]struct {
		b    PgBackupSpec
		want string
	}{
		"recovery storage": {PgBackupSpec{Endpoint: "s3e_rec", Bucket: "recovery"}, "prod/syncloud-pg/db_new"},
		"another bucket":   {PgBackupSpec{Endpoint: "s3e_rec", Bucket: "mine"}, ""},
		"another endpoint": {PgBackupSpec{Endpoint: "s3e_x", Bucket: "recovery"}, ""},
		"a chosen folder":  {PgBackupSpec{Endpoint: "s3e_rec", Bucket: "recovery", Prefix: "mine"}, "mine"},
	} {
		s := Spec{Postgres: &PostgresSpec{Backup: &c.b}}
		m.placeRestoredArchive(d, &s)
		if s.Postgres.Backup.Prefix != c.want {
			t.Errorf("%s: %q, want %q", name, s.Postgres.Backup.Prefix, c.want)
		}
	}
}

// Only members that are changing hold back the next database; a broken one
// does not stop the others for good.
func TestRollingIgnoresStuckMembers(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		connected bool
		state     string
		rolling   bool
	}{
		"starting on a connected node": {true, store.TaskStarting, true},
		"waiting for an offline node":  {false, store.TaskPending, false},
		"failed":                       {true, store.TaskFailed, false},
		"exited":                       {true, store.TaskExited, false},
		"running":                      {true, store.TaskRunning, false},
	} {
		m, now := testManager(t, c.connected)
		v, err := m.Create(ctx, CreateRequest{Name: "orders", Engine: EnginePostgres, Actor: "test"})
		if err != nil {
			t.Fatal(err)
		}
		mb := store.DatabaseMember{ID: MemberPrefix + "1", DatabaseID: v.ID, Kind: KindData, NodeID: "node_1", Desired: "running", State: store.TaskPending, CreatedAt: now}
		if err := m.st.CreateDatabaseMember(ctx, mb); err != nil {
			t.Fatal(err)
		}
		mb.State = c.state
		if err := m.st.UpdateDatabaseMember(ctx, mb, now); err != nil {
			t.Fatal(err)
		}
		if got := m.Rolling(ctx); got != c.rolling {
			t.Errorf("%s: %v", name, got)
		}
		// A rollout waiting on a broken member does not count either.
		m.rolling[v.ID] = true
		want := c.state == store.TaskRunning || c.rolling
		if got := m.Rolling(ctx); got != want {
			t.Errorf("%s, mid-rollout: %v", name, got)
		}
	}
}

// The reason shown says why backups are not on yet.
func TestProtectionReasonWithoutBackups(t *testing.T) {
	ctx := context.Background()
	m, _ := testManager(t, true)
	v, err := m.Create(ctx, CreateRequest{Name: "orders", Engine: EnginePostgres, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	reason := func() string { return itemOf(m.ProtectionItems(ctx), "orders").Reason }
	if r := reason(); !strings.Contains(r, "set up the recovery storage") {
		t.Errorf("without storage: %q", r)
	}
	withRecovery(m)
	if r := reason(); !strings.Contains(r, "once the database is ready") {
		t.Errorf("not ready: %q", r)
	}
	m.S3 = func(context.Context, string) (S3Access, error) {
		return S3Access{}, errors.New("the connection is gone")
	}
	if err := m.Protect(ctx, v.ID); err == nil {
		t.Fatal("protected with a broken connection")
	}
	if r := reason(); !strings.Contains(r, "turning backups on failed") || !strings.Contains(r, "no S3 endpoint") {
		t.Errorf("after a failure: %q", r)
	}
}

// Two snapshots of one database use one key, also when the second starts from
// a copy read before the first; a database still being restored is refused.
func TestSnapshotKeyAndHalfRestored(t *testing.T) {
	ctx := context.Background()
	m, _ := testManager(t, true)
	withRecovery(m)
	kv, err := m.Create(ctx, CreateRequest{Name: "kv", Engine: EngineValkey, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	stale := mustDB(t, m, kv.ID)
	_, _ = m.TakeSnapshot(ctx, stale) // fails: no primary, after the key
	first, _ := m.secrets(mustDB(t, m, kv.ID))
	_, _ = m.TakeSnapshot(ctx, stale)
	second, _ := m.secrets(mustDB(t, m, kv.ID))
	if first.SnapshotKey == "" || first.SnapshotKey != second.SnapshotKey {
		t.Errorf("keys %q then %q", first.SnapshotKey, second.SnapshotKey)
	}
	if err := m.updateSnapRecord(ctx, kv.ID, func(r *snapRecord) { r.Restore = &SnapshotRestoreState{Source: "old"} }); err != nil {
		t.Fatal(err)
	}
	if _, err := m.TakeSnapshot(ctx, stale); err == nil || !strings.Contains(err.Error(), "still being restored") {
		t.Errorf("a half-restored database: %v", err)
	}
	if err := m.updateSnapRecord(ctx, kv.ID, func(r *snapRecord) {
		r.Restore.Tries, r.Restore.Error = restoreTries, "NOPERM"
	}); err != nil {
		t.Fatal(err)
	}
	if r := itemOf(m.ProtectionItems(ctx), "kv").Reason; !strings.Contains(r, "restoring it from a snapshot failed: NOPERM") {
		t.Errorf("a restore that gave up: %q", r)
	}
}
