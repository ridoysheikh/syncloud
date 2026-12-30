package dbs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

// A Valkey database that lost its data loads its own newest snapshot, once.
func TestRebuildValkey(t *testing.T) {
	ctx := context.Background()
	m, now := testManager(t, true)
	s := fakeArchive(t, m)
	m.Recovery = func() (backup.Storage, bool) {
		return backup.Storage{EndpointID: "s3", Bucket: "pg-backups", Prefix: "prod"}, true
	}
	kv, err := m.Create(ctx, CreateRequest{Name: "kv", Engine: EngineValkey, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	since := now
	if err := m.RebuildValkey(ctx, kv.ID, since); err == nil || !strings.Contains(err.Error(), "kv") {
		t.Errorf("without a snapshot: %v", err)
	}
	sec, _ := m.secrets(mustDB(t, m, kv.ID))
	sec.SnapshotKey = newWalgKey()
	setSecrets(t, m, kv.ID, sec)
	st := kvStorage(t, m, kv.ID)
	for _, name := range []string{"snap-20260101T000000Z.svk", "snap-20260301T000000Z.svk"} {
		s.Put("pg-backups", st.Path(name), []byte("x"), now)
	}
	m.recordSnapshot(ctx, kv.ID, st, now.Add(-time.Hour), "", 0, nil)
	if err := m.RebuildValkey(ctx, kv.ID, since); err != nil {
		t.Fatal(err)
	}
	r := parseSnapRecord(mustDB(t, m, kv.ID).Snapshots)
	if r.Restore == nil || r.Restore.Name != "snap-20260301T000000Z.svk" || r.Restore.Done || r.Restore.Prefix != st.Prefix {
		t.Fatalf("restore: %+v", r.Restore)
	}
	if s2, _ := m.secrets(mustDB(t, m, kv.ID)); s2.RestoreSnapshotKey != sec.SnapshotKey {
		t.Error("the database's own key opens it")
	}
	if snapshotDue(Spec{Persistence: "aof"}, r, st, now.Add(24*time.Hour), "") {
		t.Error("a snapshot of the empty database is due before the load")
	}
	if healthy, backedUp, _, err := m.Rebuilt(ctx, kv.ID, since); healthy || backedUp || err != nil {
		t.Errorf("before the load: %v %v %v", healthy, backedUp, err)
	}
	// It fails every time: said, and nothing older is loaded instead.
	d := mustDB(t, m, kv.ID)
	for range restoreTries {
		m.finishRestore(ctx, d, 0, errors.New("the snapshot is damaged"))
	}
	if _, _, _, err := m.Rebuilt(ctx, kv.ID, since); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("after the last try: %v", err)
	}
	// Asked again, it tries again with the same snapshot.
	if err := m.RebuildValkey(ctx, kv.ID, since); err != nil {
		t.Fatal(err)
	}
	if r = parseSnapRecord(mustDB(t, m, kv.ID).Snapshots); r.Restore.Tries != 0 || r.Restore.Name != "snap-20260301T000000Z.svk" {
		t.Errorf("tried again: %+v", r.Restore)
	}
	// Once loaded it is never loaded over what the database holds by then.
	m.finishRestore(ctx, d, 7, nil)
	if err := m.RebuildValkey(ctx, kv.ID, since); err != nil {
		t.Fatal(err)
	}
	if r = parseSnapRecord(mustDB(t, m, kv.ID).Snapshots); !r.Restore.Done || r.Restore.Keys != 7 {
		t.Errorf("loaded again: %+v", r.Restore)
	}
	m.recordSnapshot(ctx, kv.ID, st, since.Add(time.Minute), "", 0, nil)
	if _, backedUp, _, _ := m.Rebuilt(ctx, kv.ID, since); !backedUp {
		t.Error("the new snapshot counts")
	}
	// A later loss loads again.
	if err := m.RebuildValkey(ctx, kv.ID, since.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if r = parseSnapRecord(mustDB(t, m, kv.ID).Snapshots); r.Restore.Done {
		t.Errorf("a later recovery: %+v", r.Restore)
	}
	// A cache has nothing to load.
	cache, _ := m.Create(ctx, CreateRequest{Name: "cache", Engine: EngineValkey, Actor: "test", Spec: Spec{Persistence: "none"}})
	if err := m.RebuildValkey(ctx, cache.ID, since); err != nil {
		t.Fatal(err)
	}
	if r := parseSnapRecord(mustDB(t, m, cache.ID).Snapshots); r.Restore != nil {
		t.Errorf("a cache: %+v", r.Restore)
	}
	if _, backedUp, _, err := m.Rebuilt(ctx, cache.ID, since); !backedUp || err != nil {
		t.Errorf("a cache needs no backup: %v", err)
	}
}
