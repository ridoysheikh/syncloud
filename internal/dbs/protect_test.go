package dbs

import (
	"context"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/dr"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func withRecovery(m *Manager) {
	m.S3 = func(context.Context, string) (S3Access, error) { return S3Access{URL: "http://s3:9000"}, nil }
	m.Recovery = func() (backup.Storage, bool) {
		return backup.Storage{EndpointID: "s3e_rec", Bucket: "recovery", Prefix: "prod"}, true
	}
}

func storedSpec(t *testing.T, m *Manager, id string) Spec {
	t.Helper()
	d, err := m.st.DatabaseByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	s, err := parseSpec(d.Spec)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// With recovery storage, a new database is backed up there without being
// asked.
func TestNewDatabaseIsProtected(t *testing.T) {
	ctx := context.Background()
	m, _ := testManager(t, true)
	withRecovery(m)
	v, err := m.Create(ctx, CreateRequest{Name: "orders", Engine: EnginePostgres, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	b := storedSpec(t, m, v.ID).Postgres.Backup
	if b == nil || b.Endpoint != "s3e_rec" || b.Bucket != "recovery" || b.Prefix != "prod/syncloud-pg/"+v.ID || b.EveryHours != 24 {
		t.Fatalf("backup: %+v", b)
	}
	m.Recovery = nil // no recovery storage: as before
	v, _ = m.Create(ctx, CreateRequest{Name: "plain", Engine: EnginePostgres, Actor: "test"})
	if b := storedSpec(t, m, v.ID).Postgres.Backup; b != nil {
		t.Fatalf("backup without recovery storage: %+v", b)
	}
}

func TestBackupOffStaysOff(t *testing.T) {
	ctx := context.Background()
	m, _ := testManager(t, true)
	withRecovery(m)
	v, err := m.Create(ctx, CreateRequest{Name: "scratch", Engine: EnginePostgres, Actor: "test",
		Spec: Spec{Postgres: &PostgresSpec{BackupOff: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if s := storedSpec(t, m, v.ID); s.Postgres.Backup != nil || !s.Postgres.BackupOff {
		t.Fatalf("opted out: %+v", s.Postgres)
	}
	v, _ = m.Create(ctx, CreateRequest{Name: "orders", Engine: EnginePostgres, Actor: "test"})
	s := storedSpec(t, m, v.ID)
	s.Postgres.Backup = nil // what "synctl db backup config --off" sends
	if _, err := m.Update(ctx, v.ID, s, "test"); err != nil {
		t.Fatal(err)
	}
	if s := storedSpec(t, m, v.ID); s.Postgres.Backup != nil || !s.Postgres.BackupOff {
		t.Fatalf("turned off: %+v", s.Postgres)
	}
	if got := m.Unprotected(ctx); len(got) != 0 {
		t.Errorf("an opted-out database is listed: %v", got)
	}
	s = storedSpec(t, m, v.ID)
	s.Postgres.Backup = &PgBackupSpec{Endpoint: "s3e_rec", Bucket: "recovery"}
	if _, err := m.Update(ctx, v.ID, s, "test"); err != nil {
		t.Fatal(err)
	}
	if s := storedSpec(t, m, v.ID); s.Postgres.BackupOff {
		t.Error("turned on again, still marked off")
	}
}

// Databases from before recovery storage get it, one at a time.
func TestUnprotectedAndProtect(t *testing.T) {
	ctx := context.Background()
	m, _ := testManager(t, true)
	v, err := m.Create(ctx, CreateRequest{Name: "orders", Engine: EnginePostgres, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	withRecovery(m)
	if got := m.Unprotected(ctx); len(got) != 0 {
		t.Errorf("listed before it was set up: %v", got)
	}
	st := parseState(mustDB(t, m, v.ID).State)
	st.Bootstrapped = true
	if err := m.st.SetDatabaseState(ctx, v.ID, encode(st)); err != nil {
		t.Fatal(err)
	}
	got := m.Unprotected(ctx)
	if len(got) != 1 || got[0].ID != v.ID {
		t.Fatalf("unprotected: %v", got)
	}
	if err := m.Protect(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if b := storedSpec(t, m, v.ID).Postgres.Backup; b == nil || b.Prefix != "prod/syncloud-pg/"+v.ID {
		t.Fatalf("protected: %+v", b)
	}
	if got := m.Unprotected(ctx); len(got) != 0 {
		t.Errorf("still listed: %v", got)
	}
}

func mustDB(t *testing.T, m *Manager, id string) store.Database {
	t.Helper()
	d, err := m.st.DatabaseByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func itemOf(items []dr.Item, name string) dr.Item {
	for _, it := range items {
		if it.Name == name {
			return it
		}
	}
	return dr.Item{}
}

func TestProtectionItems(t *testing.T) {
	ctx := context.Background()
	m, now := testManager(t, true)
	withRecovery(m)
	orders, _ := m.Create(ctx, CreateRequest{Name: "orders", Engine: EnginePostgres, Actor: "test"})
	m.Create(ctx, CreateRequest{Name: "scratch", Engine: EnginePostgres, Actor: "test", Spec: Spec{Postgres: &PostgresSpec{BackupOff: true}}})
	m.Create(ctx, CreateRequest{Name: "cache", Engine: EngineValkey, Actor: "test", Spec: Spec{Persistence: "none"}})
	kv, _ := m.Create(ctx, CreateRequest{Name: "kv", Engine: EngineValkey, Actor: "test"})

	items := m.ProtectionItems(ctx)
	if it := itemOf(items, "orders"); it.State != dr.StateAtRisk || it.Kind != "postgres" {
		t.Errorf("no base backup yet: %+v", it)
	}
	if it := itemOf(items, "scratch"); it.State != dr.StateAtRisk || it.Reason == "" {
		t.Errorf("turned off: %+v", it)
	}
	if it := itemOf(items, "cache"); it.State != dr.StateNotNeeded {
		t.Errorf("memory only: %+v", it)
	}
	if it := itemOf(items, "kv"); it.State != dr.StateAtRisk {
		t.Errorf("no snapshot yet: %+v", it)
	}

	run := store.DatabaseBackup{ID: BackupPrefix + "x_1", DatabaseID: orders.ID, NodeID: "node_1", Member: "m0", Trigger: "schedule", StartedAt: now.Add(-time.Hour)}
	if err := m.st.AddDatabaseBackup(ctx, run); err != nil {
		t.Fatal(err)
	}
	if _, err := m.st.FinishDatabaseBackup(ctx, run.ID, "ok", "", now.Add(-50*time.Minute)); err != nil {
		t.Fatal(err)
	}
	m.recordSnapshot(ctx, kv.ID, kvStorage(t, m, kv.ID), now.Add(-time.Hour), "", 0, nil)
	items = m.ProtectionItems(ctx)
	if it := itemOf(items, "orders"); it.State != dr.StateProtected || it.LastBackup == nil {
		t.Errorf("backed up an hour ago: %+v", it)
	}
	if it := itemOf(items, "kv"); it.State != dr.StateProtected {
		t.Errorf("snapshot an hour ago: %+v", it)
	}
}
