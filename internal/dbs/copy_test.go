package dbs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPosition(t *testing.T) {
	f := bootstrapped(t)
	a := withAdmin(t, f)
	a.current = "0/7000028"
	at, err := f.m.Position(context.Background(), f.d.ID)
	if err != nil || at != "0/7000028" {
		t.Fatalf("%q %v", at, err)
	}
	if len(a.calls) != 0 {
		t.Errorf("asking where the writes are must write nothing: %v", a.calls)
	}
}

func TestCopySpecs(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t) // its primary, m0, is on node_1
	if err := f.m.st.SetDatabaseRebuild(ctx, f.d.ID, encode(rebuildRecord{Gen: 2})); err != nil {
		t.Fatal(err)
	}
	plain, err := f.m.Create(ctx, CreateRequest{Name: "plain", Engine: EnginePostgres, Actor: "test", Spec: Spec{Postgres: &PostgresSpec{}}})
	if err != nil {
		t.Fatal(err)
	}
	cache, err := f.m.Create(ctx, CreateRequest{Name: "sessions", Engine: EngineValkey, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{f.d.ID, plain.ID, cache.ID, "db_unknown"}
	got, err := f.m.CopySpecs(ctx, "node_1", ids)
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	c := got[0]
	if c.ID != f.d.ID || c.Name != "orders" || c.Version != f.d.Version || c.Volume != Volume(f.d, KindData, 0) {
		t.Errorf("%+v", c)
	}
	// The archive it writes now is what is read; nothing lets a copy write.
	if c.Env["WALG_RESTORE_S3_PREFIX"] != "s3://pg-backups/syncloud-pg/"+f.d.ID+"/g2" || c.Env["WALG_RESTORE_LIBSODIUM_KEY"] != f.sec.WalgKey ||
		c.Env["WALG_RESTORE_BACKUP"] != "LATEST" || c.Env["WALG_RESTORE_AWS_ENDPOINT"] == "" {
		t.Errorf("env %v", c.Env)
	}
	for k := range c.Env {
		if k == "WALG_S3_PREFIX" || k == "WALG_LIBSODIUM_KEY" || strings.HasPrefix(k, "AWS_") || k == "PATRONI_CONFIG_B64" {
			t.Errorf("a copy was given %s", k)
		}
	}
	// A failover is told, so that a copy made before it is not trusted.
	if c.LastFailover != 0 {
		t.Errorf("no failover yet: %d", c.LastFailover)
	}
	f.m.event(ctx, f.d.ID, "failover", "m0", "m1", "test", "patroni")
	f.m.event(ctx, f.d.ID, "restore", "", "", "test", "syncloud")
	again, err := f.m.CopySpecs(ctx, "node_1", ids)
	if err != nil || len(again) != 1 || again[0].LastFailover == 0 {
		t.Errorf("after a failover: %+v %v", again, err)
	}
	// A primary on another server stays where it is.
	if got, err := f.m.CopySpecs(ctx, "node_2", ids); err != nil || len(got) != 0 {
		t.Errorf("from another server: %+v %v", got, err)
	}
}

func TestAdoptCopy(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	etcd := fakeEtcd(t, f)
	s := fakeArchive(t, f.m)
	base := "syncloud-pg/" + f.d.ID
	putBackup(s, base, "base_1", f.now.Add(-time.Hour))
	lost := f.onNode(t, MemberPrefix+"2", "node_gone", 1)

	since := f.now
	if err := f.m.AdoptCopy(ctx, f.d.ID, since, "0/5000000"); err != nil {
		t.Fatal(err)
	}
	rec := parseRebuild(mustDB(t, f.m, f.d.ID).Rebuild)
	if rec.Gen != 2 || rec.Rebuild == nil || !rec.Rebuild.Done || !rec.Rebuild.Copied || rec.Rebuild.RecoveredLSN != "0/5000000" || rec.Rebuild.Source.Prefix != base {
		t.Fatalf("record %+v %+v", rec, rec.Rebuild)
	}
	if !slices.Contains(*etcd, "/v3/kv/deleterange") {
		t.Errorf("the old cluster's etcd keys stay: %v", *etcd)
	}
	// The member runs on the copy: it may neither initialise nor restore.
	bs, env := bootstrapOf(t, f, f.mb)
	if bs["method"] != "refuse" || env["WALG_S3_PREFIX"] != "s3://pg-backups/"+base+"/g2" {
		t.Errorf("bootstrap %v, env %v", bs["method"], env)
	}
	members, _ := f.m.st.DatabaseMembers(ctx, f.d.ID)
	if len(members) != 1 || members[0].ID != f.mb.ID || members[0].SpecHash != "" {
		t.Errorf("members %+v (lost %s)", members, lost.ID)
	}
	if err := f.m.Reached(ctx, f.d.ID, Position{LSN: "0/5000000"}); err != nil {
		t.Errorf("it has what it was copied to: %v", err)
	}
	if err := f.m.Reached(ctx, f.d.ID, Position{LSN: "0/5000001"}); err == nil {
		t.Error("and no more than that")
	}
	if err := f.m.AdoptCopy(ctx, f.d.ID, since, "0/5000000"); err != nil {
		t.Fatal(err)
	}
	if rec := parseRebuild(mustDB(t, f.m, f.d.ID).Rebuild); rec.Gen != 2 {
		t.Errorf("asked again: generation %d", rec.Gen)
	}
}

// The server with the copy keeps it even while its agent is still arriving.
func TestAdoptCopyKeepsThePrimary(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	fakeEtcd(t, f)
	s := fakeArchive(t, f.m)
	putBackup(s, "syncloud-pg/"+f.d.ID, "base_1", f.now.Add(-time.Hour))
	f.m.nodes.Disconnected(ctx, "node_1")
	if err := f.m.AdoptCopy(ctx, f.d.ID, f.now, "0/5000000"); err != nil {
		t.Fatal(err)
	}
	members, _ := f.m.st.DatabaseMembers(ctx, f.d.ID)
	if len(members) != 1 || members[0].ID != f.mb.ID {
		t.Errorf("members %+v", members)
	}
}

func TestAdoptCopyRefuses(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	s := fakeArchive(t, f.m)
	putBackup(s, "syncloud-pg/"+f.d.ID, "base_1", f.now.Add(-time.Hour))
	if err := f.m.AdoptCopy(ctx, f.d.ID, f.now, "0/5000000"); err == nil || !strings.Contains(err.Error(), "etcd") {
		t.Errorf("without etcd: %v", err)
	}
	fakeEtcd(t, f)
	if err := f.m.AdoptCopy(ctx, f.d.ID, f.now, ""); err == nil {
		t.Error("a copy that cannot say how far it got")
	}
	if rec := parseRebuild(mustDB(t, f.m, f.d.ID).Rebuild); rec.Rebuild != nil {
		t.Errorf("recorded anyway: %+v", rec.Rebuild)
	}
}

func TestLSNBehind(t *testing.T) {
	for _, c := range []struct {
		have, want string
		behind     int64
		ok         bool
	}{
		{"0/3000000", "0/3000000", 0, true},
		{"0/2000000", "0/3000000", 16 << 20, true},
		{"1/0", "0/FF000000", -(16 << 20), true},
		{"", "0/1", 0, false},
		{"0/1", "x", 0, false},
	} {
		if behind, ok := LSNBehind(c.have, c.want); ok != c.ok || behind != c.behind {
			t.Errorf("%q %q: %d %v", c.have, c.want, behind, ok)
		}
	}
}
