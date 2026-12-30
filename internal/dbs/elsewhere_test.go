package dbs

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// lostSingle is a database with one server, on a node gone for 20 minutes,
// with a backup to restore and another server free.
func lostSingle(t *testing.T, after *int) (pgFixture, store.DatabaseMember) {
	t.Helper()
	ctx := context.Background()
	f := bootstrapped(t)
	fakeEtcd(t, f)
	s := fakeArchive(t, f.m)
	putBackup(s, "syncloud-pg/"+f.d.ID, "base_new", f.now.Add(-24*time.Hour))
	if err := f.m.st.DeleteDatabaseMember(ctx, f.mb.ID); err != nil {
		t.Fatal(err)
	}
	lost := f.onNode(t, MemberPrefix+"9", "node_gone", 0)
	f.m.nodes.Added(store.Node{ID: "node_gone", Name: "gone", Status: store.NodeNotReady, StatusAt: f.now.Add(-20 * time.Minute)})
	f.spec.RestoreAfterMinutes = after
	raw, err := json.Marshal(f.spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.m.st.SetDatabaseSpec(ctx, f.d.ID, string(raw), f.now); err != nil {
		t.Fatal(err)
	}
	f.m.up = f.now.Add(-time.Hour)
	return f, lost
}

func membersOf(t *testing.T, f pgFixture) []store.DatabaseMember {
	t.Helper()
	ms, err := f.m.st.DatabaseMembers(context.Background(), f.d.ID)
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

func TestWaitIsTheDefault(t *testing.T) {
	ctx := context.Background()
	zero := 0
	for _, after := range []*int{nil, &zero} {
		f, lost := lostSingle(t, after)
		f.m.elsewhere(ctx, mustDB(t, f.m, f.d.ID))
		if ms := membersOf(t, f); len(ms) != 1 || ms[0].ID != lost.ID {
			t.Fatalf("moved without being asked: %+v", ms)
		}
	}
}

func TestRestoreElsewhereOnce(t *testing.T) {
	ctx := context.Background()
	fifteen, thirty := 15, 30
	for name, c := range map[string]func(*pgFixture){
		"not long enough": func(f *pgFixture) { f.spec.RestoreAfterMinutes = &thirty },
		// Every server looks lost to a controller that just started.
		"the controller just started": func(f *pgFixture) { f.m.up = f.now.Add(-5 * time.Minute) },
	} {
		f, _ := lostSingle(t, &fifteen)
		c(&f)
		raw, _ := json.Marshal(f.spec)
		if err := f.m.st.SetDatabaseSpec(ctx, f.d.ID, string(raw), f.now); err != nil {
			t.Fatal(err)
		}
		f.m.elsewhere(ctx, mustDB(t, f.m, f.d.ID))
		if len(membersOf(t, f)) != 1 {
			t.Fatalf("%s: restored", name)
		}
	}
	f, _ := lostSingle(t, &fifteen)
	f.m.elsewhere(ctx, mustDB(t, f.m, f.d.ID))
	r := parseRebuild(mustDB(t, f.m, f.d.ID).Rebuild)
	if r.Rebuild == nil || r.Rebuild.Source.Backup != "base_new" || len(membersOf(t, f)) != 0 {
		t.Fatalf("not restored: %+v %+v", r.Rebuild, membersOf(t, f))
	}
	later := f.now.Add(10 * time.Minute)
	f.m.now = func() time.Time { return later }
	f.m.elsewhere(ctx, mustDB(t, f.m, f.d.ID))
	if again := parseRebuild(mustDB(t, f.m, f.d.ID).Rebuild); again.Gen != r.Gen {
		t.Errorf("restored twice: generation %d then %d", r.Gen, again.Gen)
	}
}

// The old server, back again, has its member stopped and its data kept.
func TestReturningServerIsNotStarted(t *testing.T) {
	ctx := context.Background()
	fifteen := 15
	f, lost := lostSingle(t, &fifteen)
	f.m.elsewhere(ctx, mustDB(t, f.m, f.d.ID))
	o, err := f.m.st.DatabaseOrphanByTask(ctx, lost.ID)
	if err != nil || o.NodeID != "node_gone" || o.Volume != "" {
		t.Fatalf("%+v %v", o, err)
	}
}

func TestRestoreAfterAtLeastTenMinutes(t *testing.T) {
	for minutes, ok := range map[int]bool{0: true, 10: true, 60: true, 5: false, -1: false} {
		s := Spec{RestoreAfterMinutes: &minutes}
		if err := s.normalizeNodes(); (err == nil) != ok {
			t.Errorf("%d: %v", minutes, err)
		}
	}
}
