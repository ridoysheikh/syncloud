package dbs

import (
	"context"
	"testing"
)

// Deleting a database keeps where its backups are and the key that opens
// them, so a mistake can be undone; one without backups keeps nothing.
func TestDeleteKeepsArchive(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	plain, err := f.m.Create(ctx, CreateRequest{Name: "plain", Engine: EnginePostgres, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{f.d.ID, plain.ID} {
		if err := f.m.Delete(ctx, id); err != nil {
			t.Fatal(err)
		}
		f.m.reconcile(ctx, id)
	}
	kept, err := f.m.KeptArchives(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 {
		t.Fatalf("kept: %+v", kept)
	}
	k := kept[0]
	if k.Name != "orders" || k.Engine != EnginePostgres || k.Bucket != "pg-backups" || k.Prefix != "syncloud-pg/"+f.d.ID || k.Database != "orders" {
		t.Errorf("kept: %+v", k)
	}
	if key, err := f.m.keptKey(ctx, k.ID); err != nil || key != f.sec.WalgKey {
		t.Errorf("key: %q %v", key, err)
	}
}

func TestRestoreFromKept(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	if err := f.m.Delete(ctx, f.d.ID); err != nil {
		t.Fatal(err)
	}
	f.m.reconcile(ctx, f.d.ID)
	kept, _ := f.m.KeptArchives(ctx)
	if len(kept) != 1 {
		t.Fatalf("kept: %+v", kept)
	}
	r := &PgRestore{Kept: kept[0].ID}
	if err := f.m.resolveKept(ctx, r); err != nil {
		t.Fatal(err)
	}
	a := r.Archive
	if a == nil || r.Kept != "" || a.Key != f.sec.WalgKey || a.KeyTransform != "hex" || a.Database != "orders" ||
		a.Bucket != "pg-backups" || a.Prefix != "syncloud-pg/"+f.d.ID {
		t.Errorf("restore: %+v %+v", r, a)
	}
	if err := f.m.resolveKept(ctx, &PgRestore{Kept: "kept_nope"}); err == nil {
		t.Error("an unknown kept archive was accepted")
	}
}

func TestPurgeKept(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	_ = f.m.Delete(ctx, f.d.ID)
	f.m.reconcile(ctx, f.d.ID)
	kept, _ := f.m.KeptArchives(ctx)
	if err := f.m.PurgeKept(ctx, kept[0].ID); err != nil {
		t.Fatal(err)
	}
	if kept, _ := f.m.KeptArchives(ctx); len(kept) != 0 {
		t.Errorf("still kept: %+v", kept)
	}
}
