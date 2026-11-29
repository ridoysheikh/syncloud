package dbs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// fakeEtcd answers for a healthy platform etcd and notes what was asked.
func fakeEtcd(t *testing.T, f pgFixture) *[]string {
	t.Helper()
	ctx := context.Background()
	calls := &[]string{}
	old := etcdHTTP.Transport
	t.Cleanup(func() { etcdHTTP.Transport = old })
	etcdHTTP.Transport = etcdFake(func(_, path string) (int, string) {
		*calls = append(*calls, path)
		return 200, `{"token":"t"}`
	})
	mb := store.EtcdMember{ID: EtcdPrefix + "1", NodeID: "node_1", State: store.TaskPending, Cluster: "e0=" + etcdPeerURL(0), NewCluster: true, CreatedAt: f.now}
	if err := f.m.st.CreateEtcdMember(ctx, mb); err != nil {
		t.Fatal(err)
	}
	mb.State, mb.IP = store.TaskRunning, "10.0.0.2"
	if err := f.m.st.UpdateEtcdMember(ctx, mb, f.now); err != nil {
		t.Fatal(err)
	}
	f.m.etcdUp = true
	return calls
}

// bootstrapped is the fixture as a backup restores it: it had data.
func bootstrapped(t *testing.T) pgFixture {
	f := newPgFixture(t)
	f.st.Bootstrapped, f.st.Initialized, f.st.SystemID, f.st.DCSHash = true, true, "7000000000000000001", "abc"
	if err := f.m.st.SetDatabaseState(context.Background(), f.d.ID, encode(f.st)); err != nil {
		t.Fatal(err)
	}
	f.d = mustDB(t, f.m, f.d.ID)
	return f
}

func (f pgFixture) onNode(t *testing.T, id, node string, ordinal int) store.DatabaseMember {
	t.Helper()
	mb := store.DatabaseMember{ID: id, DatabaseID: f.d.ID, Kind: KindData, Ordinal: ordinal, NodeID: node, Desired: "running", State: store.TaskPending, CreatedAt: f.now}
	if err := f.m.st.CreateDatabaseMember(context.Background(), mb); err != nil {
		t.Fatal(err)
	}
	return mb
}

func TestPlanRecovery(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t) // m0 is on node_1, the primary
	f.onNode(t, MemberPrefix+"2", "node_2", 1)
	vol := func(ordinal int) string { return Volume(f.d, KindData, ordinal) }
	set := func(ids ...string) map[string]bool {
		out := map[string]bool{}
		for _, id := range ids {
			out[id] = true
		}
		return out
	}
	for name, c := range map[string]struct {
		nodes   NodeReport
		action  string
		primary int
		missing bool
	}{
		"the primary survives":       {NodeReport{Connected: set("node_1", "node_2"), Volumes: map[string]map[string]bool{"node_1": set(vol(0)), "node_2": set(vol(1))}}, ActionNone, 0, false},
		"only a replica survives":    {NodeReport{Connected: set("node_1", "node_2"), Volumes: map[string]map[string]bool{"node_1": {}, "node_2": set(vol(1))}}, ActionFailover, 1, false},
		"the primary may still come": {NodeReport{Connected: set("node_2"), Volumes: map[string]map[string]bool{"node_2": set(vol(1))}}, ActionWait, 0, false},
		"the primary will not come":  {NodeReport{Connected: set("node_2"), Gone: set("node_1"), Volumes: map[string]map[string]bool{"node_2": set(vol(1))}}, ActionFailover, 1, false},
		"a node not yet connected":   {NodeReport{Connected: set("node_1"), Volumes: map[string]map[string]bool{"node_1": {}}}, ActionWait, 0, false},
		"everything lost":            {NodeReport{Connected: set("node_1"), Gone: set("node_2"), Volumes: map[string]map[string]bool{"node_1": {}}}, ActionRestore, 0, false},
		// An agent too old to say: take it the data is there.
		"unknown volumes":            {NodeReport{Connected: set("node_1", "node_2")}, ActionNone, 0, false},
		"the survivor lost its data": {NodeReport{Connected: set("node_1"), Gone: set("node_2"), Volumes: map[string]map[string]bool{"node_1": set(vol(0))}}, ActionRestore, 0, true},
	} {
		if c.missing {
			f.m.missing[f.d.ID] = true
		}
		p, err := f.m.PlanRecovery(ctx, f.d.ID, c.nodes)
		delete(f.m.missing, f.d.ID)
		if err != nil || p.Action != c.action || (c.action == ActionFailover && p.Primary != c.primary) {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	if err := f.m.UseSurvivor(ctx, f.d.ID, 1); err != nil {
		t.Fatal(err)
	}
	// node_2 is not connected in this fixture, node_1 is: the survivor stays
	// even so.
	st := parseState(mustDB(t, f.m, f.d.ID).State)
	members, _ := f.m.st.DatabaseMembers(ctx, f.d.ID)
	if st.Primary != 1 || !slices.ContainsFunc(members, func(m store.DatabaseMember) bool { return m.Ordinal == 1 }) {
		t.Errorf("primary %d, members %+v", st.Primary, members)
	}
}

func bootstrapOf(t *testing.T, f pgFixture, mb store.DatabaseMember) (map[string]any, map[string]string) {
	t.Helper()
	cfg, env := patroniOf(t, f, mb)
	return cfg["bootstrap"].(map[string]any), env
}

// patroniOf is the Patroni settings and environment a member is sent.
func patroniOf(t *testing.T, f pgFixture, mb store.DatabaseMember) (map[string]any, map[string]string) {
	t.Helper()
	d := mustDB(t, f.m, f.d.ID)
	spec, _ := parseSpec(d.Spec)
	spec.ForEngine(d.Engine)
	ts, _, err := f.m.memberSpec(d, spec, parseState(d.State), f.sec, mb)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(ts.Env["PATRONI_CONFIG_B64"])
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg, ts.Env
}

func TestStartRebuild(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	etcd := fakeEtcd(t, f)
	s := fakeArchive(t, f.m)
	base := "syncloud-pg/" + f.d.ID
	putBackup(s, base, "base_old", f.now.Add(-48*time.Hour))
	putBackup(s, base, "base_new", f.now.Add(-24*time.Hour))
	s.Put("pg-backups", base+"/g2/wal_005/000000020000000000000001.zst", []byte("x"), f.now) // an unfinished one
	lost := f.onNode(t, MemberPrefix+"2", "node_gone", 1)

	if err := f.m.StartRebuild(ctx, f.d.ID, f.now, nil); err != nil {
		t.Fatal(err)
	}
	d := mustDB(t, f.m, f.d.ID)
	rec := parseRebuild(d.Rebuild)
	if rec.Gen != 3 || rec.Rebuild == nil || rec.Rebuild.Source.Prefix != base || rec.Rebuild.Source.Backup != "base_new" || rec.Rebuild.Done {
		t.Fatalf("record: %+v %+v", rec, rec.Rebuild)
	}
	bs, env := bootstrapOf(t, f, f.mb)
	if bs["method"] != "walg" || env["WALG_S3_PREFIX"] != "s3://pg-backups/"+base+"/g3" || env["WALG_RESTORE_S3_PREFIX"] != "s3://pg-backups/"+base ||
		env["WALG_RESTORE_BACKUP"] != "base_new" || env["WALG_RESTORE_LIBSODIUM_KEY"] != f.sec.WalgKey || env["WALG_PREVENT_WAL_OVERWRITE"] != "true" {
		t.Errorf("bootstrap %v, env %v", bs["method"], env)
	}
	members, _ := f.m.st.DatabaseMembers(ctx, d.ID)
	if len(members) != 1 || members[0].ID != f.mb.ID || members[0].SpecHash != "" {
		t.Errorf("members: %+v", members)
	}
	if o, err := f.m.st.DatabaseOrphanByTask(ctx, lost.ID); err != nil || o.Volume != "" {
		t.Errorf("the lost member is stopped when it returns, its volume left: %+v %v", o, err)
	}
	if st := parseState(d.State); st.DCSHash != "" || !st.Bootstrapped {
		t.Errorf("state: %+v", st)
	}
	if !slices.Contains(*etcd, "/v3/kv/deleterange") {
		t.Errorf("the old cluster's etcd keys stay: %v", *etcd)
	}
	if err := f.m.StartRebuild(ctx, f.d.ID, f.now, nil); err != nil {
		t.Fatal(err)
	}
	if rec := parseRebuild(mustDB(t, f.m, f.d.ID).Rebuild); rec.Gen != 3 {
		t.Errorf("started again: generation %d", rec.Gen)
	}
	// An earlier moment, chosen by a person, is a new attempt.
	to := f.now.Add(-30 * time.Hour)
	s.Put("pg-backups", base+"/wal_005/000000010000000000000009.zst", []byte("x"), f.now)
	if err := f.m.StartRebuild(ctx, f.d.ID, f.now, &to); err != nil {
		t.Fatal(err)
	}
	rec = parseRebuild(mustDB(t, f.m, f.d.ID).Rebuild)
	if rec.Gen != 4 || rec.Rebuild.Source.Backup != "base_old" || rec.Rebuild.Source.TargetTime == nil || !rec.Rebuild.Source.TargetTime.Equal(to) {
		t.Errorf("to a moment: %+v %+v", rec, rec.Rebuild)
	}

	// A primary of this database: the rebuild is done, and the data is
	// never initialised again.
	oldP := patroniHTTP.Transport
	t.Cleanup(func() { patroniHTTP.Transport = oldP })
	patroniHTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(
			`{"state":"running","role":"primary","database_system_identifier":"7000000000000000001"}`))}, nil
	})
	mb := members[0]
	mb.State, mb.IP = store.TaskRunning, "10.0.0.9"
	if err := f.m.st.UpdateDatabaseMember(ctx, mb, f.now); err != nil {
		t.Fatal(err)
	}
	d = mustDB(t, f.m, f.d.ID)
	f.m.probe(ctx, d)
	rec = parseRebuild(mustDB(t, f.m, f.d.ID).Rebuild)
	if rec.Rebuild == nil || !rec.Rebuild.Done || rec.Gen != 4 {
		t.Fatalf("after the primary answered: %+v", rec.Rebuild)
	}
	// Recovered once the primary is up and a new backup has succeeded.
	since := rec.Rebuild.Since
	healthy, backedUp, _, err := f.m.Rebuilt(ctx, f.d.ID, since)
	if !healthy || backedUp || err != nil {
		t.Errorf("before the first backup: %v %v %v", healthy, backedUp, err)
	}
	run := store.DatabaseBackup{ID: BackupPrefix + "x_9", DatabaseID: f.d.ID, NodeID: "node_1", Member: "m0", Trigger: "manual", StartedAt: since.Add(time.Minute)}
	if err := f.m.st.AddDatabaseBackup(ctx, run); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.st.FinishDatabaseBackup(ctx, run.ID, "ok", "", since.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if healthy, backedUp, _, err = f.m.Rebuilt(ctx, f.d.ID, since); !healthy || !backedUp || err != nil {
		t.Errorf("after it: %v %v %v", healthy, backedUp, err)
	}
	bs, env = bootstrapOf(t, f, mb)
	if bs["method"] != "refuse" || env["WALG_S3_PREFIX"] != "s3://pg-backups/"+base+"/g4" {
		t.Errorf("afterwards: bootstrap %v, %s", bs["method"], env["WALG_S3_PREFIX"])
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRebuildWithNothingToRestore(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	fakeEtcd(t, f)
	fakeArchive(t, f.m)
	err := f.m.StartRebuild(ctx, f.d.ID, f.now, nil)
	if err == nil || !strings.Contains(err.Error(), "orders") || !strings.Contains(err.Error(), "no base backup") {
		t.Fatal(err)
	}
	if d := mustDB(t, f.m, f.d.ID); d.Rebuild != "" {
		t.Errorf("recorded: %s", d.Rebuild)
	}
	// Without backups at all.
	spec := storedSpec(t, f.m, f.d.ID)
	spec.Postgres.Backup = nil
	if err := f.m.st.SetDatabaseSpec(ctx, f.d.ID, encode(spec), f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.m.StartRebuild(ctx, f.d.ID, f.now, nil); err == nil || !strings.Contains(err.Error(), "no backups") {
		t.Errorf("without backups: %v", err)
	}
}

// A database restored earlier from another one rebuilds from its own
// archive, never from that old source.
func TestRebuildUsesTheDatabasesOwnArchive(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	fakeEtcd(t, f)
	s := fakeArchive(t, f.m)
	f.st.Restore = &RestoreState{Source: "db_old", SourceName: "old", Endpoint: "s3", Bucket: "pg-backups", Prefix: "syncloud-pg/db_old", Backup: "base_x"}
	if err := f.m.st.SetDatabaseState(ctx, f.d.ID, encode(f.st)); err != nil {
		t.Fatal(err)
	}
	base := "syncloud-pg/" + f.d.ID
	putBackup(s, base, "base_own", f.now.Add(-time.Hour))
	if err := f.m.StartRebuild(ctx, f.d.ID, f.now, nil); err != nil {
		t.Fatal(err)
	}
	if _, env := bootstrapOf(t, f, f.mb); env["WALG_RESTORE_S3_PREFIX"] != "s3://pg-backups/"+base || env["WALG_RESTORE_BACKUP"] != "base_own" {
		t.Errorf("env %v", env)
	}
}
