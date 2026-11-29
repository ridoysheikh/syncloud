package dbs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// A rebuild left unfinished by an earlier recovery (its server was lost too)
// is not carried on: the next one writes a generation of its own, from the
// newest one with a base backup. A rebuild finished in this recovery is not
// started again.
func TestRebuildOfAnEarlierRecoveryIsAbandoned(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	etcd := fakeEtcd(t, f)
	s := fakeArchive(t, f.m)
	base := "syncloud-pg/" + f.d.ID
	putBackup(s, base, "base_1", f.now.Add(-48*time.Hour))
	putBackup(s, base+"/g2", "base_2", f.now.Add(-time.Hour))
	old := rebuildRecord{Gen: 2, Rebuild: &RebuildState{Since: f.now.Add(-2 * time.Hour),
		Source: RestoreState{Source: f.d.ID, Endpoint: "s3", Bucket: "pg-backups", Prefix: base, Backup: "base_1"}}}
	if err := f.m.st.SetDatabaseRebuild(ctx, f.d.ID, encode(old)); err != nil {
		t.Fatal(err)
	}
	since := f.now.Add(-time.Minute) // this recovery
	if err := f.m.StartRebuild(ctx, f.d.ID, since, nil); err != nil {
		t.Fatal(err)
	}
	rec := parseRebuild(mustDB(t, f.m, f.d.ID).Rebuild)
	if rec.Gen != 3 || rec.Rebuild.Source.Prefix != base+"/g2" || rec.Rebuild.Source.Backup != "base_2" {
		t.Fatalf("%+v %+v", rec, rec.Rebuild)
	}
	// The primary came up; a later failure does not restore again over it.
	f.m.finishRebuild(ctx, f.d.ID, f.sec, "127.0.0.1")
	*etcd = nil
	if err := f.m.StartRebuild(ctx, f.d.ID, since, nil); err != nil {
		t.Fatal(err)
	}
	if rec := parseRebuild(mustDB(t, f.m, f.d.ID).Rebuild); rec.Gen != 3 || !rec.Rebuild.Done || slices.Contains(*etcd, "/v3/kv/deleterange") {
		t.Errorf("started again: generation %d, done %v, etcd %v", rec.Gen, rec.Rebuild.Done, *etcd)
	}
}

// Where the data survived, a rebuild left over from an earlier recovery must
// never run on an empty member beside it.
func TestKeepDataSettlesAnOldRebuild(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	old := rebuildRecord{Gen: 2, Rebuild: &RebuildState{Since: f.now.Add(-2 * time.Hour), Source: RestoreState{Prefix: "x", Backup: "b"}}}
	if err := f.m.st.SetDatabaseRebuild(ctx, f.d.ID, encode(old)); err != nil {
		t.Fatal(err)
	}
	if err := f.m.KeepData(ctx, f.d.ID); err != nil {
		t.Fatal(err)
	}
	if bs, _ := bootstrapOf(t, f, f.mb); bs["method"] != "refuse" {
		t.Errorf("bootstrap %v", bs["method"])
	}
	if rec := parseRebuild(mustDB(t, f.m, f.d.ID).Rebuild); rec.Gen != 2 {
		t.Errorf("generation %d", rec.Gen)
	}
}

// A member given up on is stopped when its server returns, also during the
// recovery, so it cannot join the cluster again; its volume stays.
func TestLostMembersAreStoppedButKeepTheirData(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	fakeEtcd(t, f)
	s := fakeArchive(t, f.m)
	putBackup(s, "syncloud-pg/"+f.d.ID, "base_1", f.now.Add(-time.Hour))
	lost := f.onNode(t, MemberPrefix+"2", "node_gone", 1)
	if err := f.m.StartRebuild(ctx, f.d.ID, f.now, nil); err != nil {
		t.Fatal(err)
	}
	f.m.Hold = func(string) bool { return true } // still recovering
	stop, volumes := f.m.unknownMember(ctx, lost.ID)
	if !stop || len(volumes) != 0 {
		t.Errorf("a member given up on: stop %v, volumes %v", stop, volumes)
	}
	if stop, _ := f.m.unknownMember(ctx, MemberPrefix+"newer"); stop {
		t.Error("a container nobody here knows is stopped during a recovery")
	}
	orphan := store.DatabaseOrphan{TaskID: MemberPrefix + "removed", NodeID: "node_1", Volume: "syncloud-db-x-m1", CreatedAt: f.now}
	if err := f.m.st.AddDatabaseOrphan(ctx, orphan); err != nil {
		t.Fatal(err)
	}
	if stop, _ := f.m.unknownMember(ctx, orphan.TaskID); stop {
		t.Error("a volume is removed during a recovery")
	}
	f.m.Hold = nil
	if stop, volumes := f.m.unknownMember(ctx, orphan.TaskID); !stop || !slices.Equal(volumes, []string{orphan.Volume}) {
		t.Errorf("afterwards: %v %v", stop, volumes)
	}
}

// Servers given up on are named, with the volumes that may hold newer data.
func TestPlanNamesWhatDidNotReturn(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	f.onNode(t, MemberPrefix+"2", "node_2", 1)
	p, err := f.m.PlanRecovery(ctx, f.d.ID, NodeReport{Connected: map[string]bool{"node_1": true}, Gone: map[string]bool{"node_2": true},
		Volumes: map[string]map[string]bool{"node_1": {}}})
	if err != nil || p.Action != ActionRestore || len(p.Absent) != 1 || !strings.Contains(p.Absent[0], Volume(f.d, KindData, 1)) {
		t.Errorf("%+v %v", p, err)
	}
}

// With nothing in the storage there is nothing to bring back, which is told
// apart from a failure to look.
func TestNothingToRestore(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	fakeEtcd(t, f)
	s := fakeArchive(t, f.m)
	if err := f.m.StartRebuild(ctx, f.d.ID, f.now, nil); !errors.Is(err, backup.ErrNothingToRestore) {
		t.Errorf("no base backup: %v", err)
	}
	putBackup(s, "syncloud-pg/"+f.d.ID, "base_1", f.now.Add(-time.Hour))
	to := f.now.Add(-48 * time.Hour)
	if err := f.m.StartRebuild(ctx, f.d.ID, f.now, &to); err == nil || errors.Is(err, backup.ErrNothingToRestore) {
		t.Errorf("none before the moment chosen: %v", err)
	}
	f.m.S3 = func(context.Context, string) (S3Access, error) { return S3Access{}, errors.New("unreachable") }
	if err := f.m.StartRebuild(ctx, f.d.ID, f.now, nil); err == nil || errors.Is(err, backup.ErrNothingToRestore) {
		t.Errorf("unreachable storage: %v", err)
	}
	spec := storedSpec(t, f.m, f.d.ID)
	spec.Postgres.Backup = nil
	if err := f.m.st.SetDatabaseSpec(ctx, f.d.ID, encode(spec), f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.m.StartRebuild(ctx, f.d.ID, f.now, nil); !errors.Is(err, backup.ErrNothingToRestore) {
		t.Errorf("no backups at all: %v", err)
	}
	m, now := testManager(t, true)
	withRecovery(m)
	fakeArchive(t, m)
	kv, err := m.Create(ctx, CreateRequest{Name: "kv", Engine: EngineValkey, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RebuildValkey(ctx, kv.ID, now); !errors.Is(err, backup.ErrNothingToRestore) {
		t.Errorf("valkey without a snapshot: %v", err)
	}
}
