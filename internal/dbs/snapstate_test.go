package dbs

import (
	"context"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/dr"
)

// The reconciler and others save the database's state from a copy they read
// earlier. That must not undo what a snapshot or a restore recorded: a lost
// "restore done" would load the snapshot again over live data.
func TestStaleStateWriteKeepsSnapshotRecord(t *testing.T) {
	ctx := context.Background()
	m, now := testManager(t, true)
	withRecovery(m)
	kv, err := m.Create(ctx, CreateRequest{Name: "kv", Engine: EngineValkey, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	stale := mustDB(t, m, kv.ID).State
	m.recordSnapshot(ctx, kv.ID, kvStorage(t, m, kv.ID), now.Add(-time.Hour), "", 0, nil)
	if err := m.st.SetDatabaseState(ctx, kv.ID, stale); err != nil {
		t.Fatal(err)
	}
	if it := itemOf(m.ProtectionItems(ctx), "kv"); it.State != dr.StateProtected {
		t.Errorf("the snapshot was forgotten: %+v", it)
	}
}

// A snapshot stays in the storage it was written to. After the recovery
// storage changes, it counts for nothing there, and a deleted database's
// kept record still points at where its snapshots are.
func TestSnapshotsStayWhereTheyWereTaken(t *testing.T) {
	ctx := context.Background()
	for name, newStorage := range map[string]func() (backup.Storage, bool){
		"changed": func() (backup.Storage, bool) { return backup.Storage{EndpointID: "s3e_new", Bucket: "other"}, true },
		"off":     func() (backup.Storage, bool) { return backup.Storage{}, false },
	} {
		m, now := testManager(t, true)
		withRecovery(m)
		kv, err := m.Create(ctx, CreateRequest{Name: "kv", Engine: EngineValkey, Actor: "test"})
		if err != nil {
			t.Fatal(err)
		}
		sec, _ := m.secrets(mustDB(t, m, kv.ID))
		sec.SnapshotKey = newWalgKey()
		setSecrets(t, m, kv.ID, sec)
		m.recordSnapshot(ctx, kv.ID, kvStorage(t, m, kv.ID), now.Add(-time.Hour), "", 0, nil)

		m.Recovery = newStorage
		if it := itemOf(m.ProtectionItems(ctx), "kv"); it.State != dr.StateAtRisk {
			t.Errorf("%s: %+v", name, it)
		}
		if err := m.Delete(ctx, kv.ID); err != nil {
			t.Fatal(err)
		}
		m.reconcile(ctx, kv.ID)
		kept, err := m.KeptArchives(ctx)
		if err != nil || len(kept) != 1 {
			t.Fatalf("%s: kept %+v %v", name, kept, err)
		}
		if k := kept[0]; k.Endpoint != "s3e_rec" || k.Bucket != "recovery" || k.Prefix != "prod/syncloud-valkey/"+kv.ID {
			t.Errorf("%s: kept at %s %s %s", name, k.Endpoint, k.Bucket, k.Prefix)
		}
	}
}

// A restore that finished must not run again, even when asked from a copy of
// the database read before it finished.
func TestFinishedRestoreIsNotRunAgain(t *testing.T) {
	ctx := context.Background()
	m, _ := testManager(t, true)
	withRecovery(m)
	kv, err := m.Create(ctx, CreateRequest{Name: "kv", Engine: EngineValkey, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.updateSnapRecord(ctx, kv.ID, func(r *snapRecord) { r.Restore = &SnapshotRestoreState{Source: "old", Name: "snap-1.svk"} }); err != nil {
		t.Fatal(err)
	}
	stale := mustDB(t, m, kv.ID)
	d, _, ok := m.claimRestore(ctx, kv.ID)
	if !ok {
		t.Fatal("a pending restore was not claimed")
	}
	m.finishRestore(ctx, d, 3, nil)
	m.snapMu.Unlock()
	if err := m.st.SetDatabaseState(ctx, kv.ID, stale.State); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := m.claimRestore(ctx, stale.ID); ok {
		t.Error("the finished restore would run again")
	}
}

func kvStorage(t *testing.T, m *Manager, id string) backup.Storage {
	t.Helper()
	s, ok := m.snapshotStorage(mustDB(t, m, id))
	if !ok {
		t.Fatal("no recovery storage")
	}
	return s
}

func setSecrets(t *testing.T, m *Manager, id string, sec Secrets) {
	t.Helper()
	if err := m.st.SetDatabaseSecrets(context.Background(), id, m.box.Seal([]byte(encode(sec)), aad(id))); err != nil {
		t.Fatal(err)
	}
}
