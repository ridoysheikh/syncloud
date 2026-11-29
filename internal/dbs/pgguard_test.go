package dbs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// pgFixture is a PostgreSQL database with backups and one running data member
// on a connected node.
type pgFixture struct {
	m    *Manager
	now  time.Time
	d    store.Database
	spec Spec
	st   State
	sec  Secrets
	mb   store.DatabaseMember
}

func newPgFixture(t *testing.T) pgFixture {
	t.Helper()
	ctx := context.Background()
	m, now := testManager(t, true)
	m.S3 = func(context.Context, string) (S3Access, error) {
		return S3Access{URL: "http://s3:9000", AccessKeyID: "ak", SecretAccessKey: "sk", PathStyle: true}, nil
	}
	v, err := m.Create(ctx, CreateRequest{Name: "orders", Engine: EnginePostgres, Actor: "test",
		Spec: Spec{Postgres: &PostgresSpec{Backup: &PgBackupSpec{Endpoint: "s3", Bucket: "pg-backups"}}}})
	if err != nil {
		t.Fatal(err)
	}
	f := pgFixture{m: m, now: now}
	if f.d, err = m.st.DatabaseByID(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if f.spec, err = parseSpec(f.d.Spec); err != nil {
		t.Fatal(err)
	}
	f.st = parseState(f.d.State)
	if f.sec, err = m.secrets(f.d); err != nil {
		t.Fatal(err)
	}
	f.mb = f.addMember(t, MemberPrefix+"1", 0)
	return f
}

func (f pgFixture) addMember(t *testing.T, id string, ordinal int) store.DatabaseMember {
	t.Helper()
	ctx := context.Background()
	mb := store.DatabaseMember{ID: id, DatabaseID: f.d.ID, Kind: KindData, Ordinal: ordinal, NodeID: "node_1",
		Desired: "running", State: store.TaskPending, CreatedAt: f.now}
	if err := f.m.st.CreateDatabaseMember(ctx, mb); err != nil {
		t.Fatal(err)
	}
	mb.State, mb.IP = store.TaskRunning, "10.0.0.1"
	if err := f.m.st.UpdateDatabaseMember(ctx, mb, f.now); err != nil {
		t.Fatal(err)
	}
	return mb
}

func decodeBootstrap(t *testing.T, ts *agentv1.TaskSpec) map[string]any {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(ts.Env["PATRONI_CONFIG_B64"])
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg["bootstrap"].(map[string]any)
}

func patroniTask(st State, walg map[string]string) *agentv1.TaskSpec {
	d := store.Database{ID: "db_abc", Name: "orders", Engine: EnginePostgres}
	s := Spec{Postgres: &PostgresSpec{}}
	s.ForEngine(EnginePostgres)
	_ = s.Normalize()
	return pgTaskSpec("img", d, s, st, Secrets{}, store.DatabaseMember{ID: "dbm_1", Kind: KindData}, nil, nil, nil, walg)
}

func TestProtectPgSpec(t *testing.T) {
	walg := map[string]string{"WALG_S3_PREFIX": "s3://b/p"}

	fresh := patroniTask(State{}, walg)
	if err := protectPgSpec(fresh, false); err != nil {
		t.Fatal(err)
	}
	if b := decodeBootstrap(t, fresh); b["method"] != nil || b["initdb"] == nil {
		t.Errorf("a new database must initialise: %v", b)
	}
	if fresh.Env["WALG_PREVENT_WAL_OVERWRITE"] != "true" {
		t.Error("archiving without overwrite prevention")
	}

	restored := patroniTask(State{Restore: &RestoreState{Backup: "base_1"}}, walg)
	if err := protectPgSpec(restored, true); err != nil {
		t.Fatal(err)
	}
	b := decodeBootstrap(t, restored)
	refuse, _ := b["refuse"].(map[string]any)
	cmd, _ := refuse["command"].(string)
	if b["method"] != "refuse" || b["walg"] != nil || !strings.Contains(cmd, "exit 1") {
		t.Errorf("bootstrap still possible: %v", b)
	}

	plain := patroniTask(State{}, nil)
	if err := protectPgSpec(plain, true); err != nil {
		t.Fatal(err)
	}
	if _, set := plain.Env["WALG_PREVENT_WAL_OVERWRITE"]; set {
		t.Error("no archive, no WAL-G setting")
	}

	valkey := &agentv1.TaskSpec{Env: map[string]string{"PERSISTENCE": "aof"}}
	if err := protectPgSpec(valkey, true); err != nil || len(valkey.Env) != 1 {
		t.Errorf("a Valkey member changed: %v %v", valkey.Env, err)
	}
}

// Upgrades restart nothing: the recorded hash is the unprotected spec's.
func TestSendKeepsSpecHash(t *testing.T) {
	f := newPgFixture(t)
	withData := f.st
	withData.Bootstrapped, withData.Initialized = true, true
	for _, st := range []State{f.st, withData} {
		mb := f.mb
		f.m.send(context.Background(), f.d, f.spec, st, f.sec, &mb)
		if want := specHash(f.m.taskSpec(f.d, f.spec, st, f.sec, f.mb)); mb.SpecHash != want {
			t.Errorf("hash %s, want %s", mb.SpecHash, want)
		}
	}
}

func TestObserveLeader(t *testing.T) {
	st := State{}
	if observeLeader(&st, -1, "") || st.HasData() {
		t.Error("no leader, no data")
	}
	if !observeLeader(&st, 0, "") || !st.HasData() || observeLeader(&st, 0, "") {
		t.Errorf("first leader is recorded once: %+v", st)
	}
	// The cluster's system identifier is recorded once, when the database is
	// established: a first bootstrap that fails late may initialise again.
	if observeLeader(&st, 0, "000") || st.SystemID != "" {
		t.Errorf("recorded before the database was established: %+v", st)
	}
	st.Bootstrapped = true
	if !observeLeader(&st, 0, "111") || st.SystemID != "111" || observeLeader(&st, 0, "222") || st.SystemID != "111" {
		t.Errorf("system identifier: %+v", st)
	}
	if !(State{Bootstrapped: true}).HasData() {
		t.Error("existing databases have data")
	}
}

func (f pgFixture) bootstrapFails() {
	f.m.onTaskEvent(store.Node{ID: "node_1"}, &agentv1.TaskEvent{TaskId: f.mb.ID, Kind: "exited",
		Message: "container exited with code 1; last output:\nPatroniFatalException: Failed to bootstrap cluster"})
}

func (f pgFixture) markHasData(t *testing.T) {
	t.Helper()
	st := f.st
	st.Bootstrapped = true
	if err := f.m.st.SetDatabaseState(context.Background(), f.d.ID, encode(st)); err != nil {
		t.Fatal(err)
	}
}

func (f pgFixture) health(t *testing.T) string {
	t.Helper()
	d, err := f.m.st.DatabaseByID(context.Background(), f.d.ID)
	if err != nil {
		t.Fatal(err)
	}
	return f.m.View(context.Background(), d).Health
}

func TestDataMissing(t *testing.T) {
	f := newPgFixture(t) // never had data
	f.bootstrapFails()
	if f.m.dataMissing(f.d.ID) {
		t.Error("a failed first bootstrap is not data loss")
	}

	f.markHasData(t)
	f.bootstrapFails()
	if f.m.dataMissing(f.d.ID) {
		t.Error("marked at the first failure: a surviving member may still take over")
	}
	f.later(dataMissingAfter + time.Second)
	f.bootstrapFails()
	if !f.m.dataMissing(f.d.ID) {
		t.Fatal("not marked")
	}
	if h := f.health(t); h != "data-missing" {
		t.Errorf("health %q", h)
	}
	events, err := f.m.st.DatabaseEvents(context.Background(), f.d.ID, 20, "")
	if err != nil {
		t.Fatal(err)
	}
	f.bootstrapFails() // the container restarts and fails again
	again, _ := f.m.st.DatabaseEvents(context.Background(), f.d.ID, 20, "")
	if len(events) == 0 || events[0].Kind != "data-missing" || len(again) != len(events) {
		t.Errorf("one event for one loss: %+v then %d", events, len(again))
	}
	f.m.setLive(f.mb.ID, &Live{Role: "master"}) // the data is back
	if h := f.health(t); h == "data-missing" {
		t.Error("a leader outranks an earlier failure")
	}
}

func TestSurvivingReplicaIsNotDataMissing(t *testing.T) {
	f := newPgFixture(t)
	f.markHasData(t)
	other := f.addMember(t, MemberPrefix+"2", 1)
	f.m.setLive(other.ID, &Live{Role: "master"})
	f.bootstrapFails()
	f.later(dataMissingAfter + time.Second)
	f.bootstrapFails()
	if f.m.dataMissing(f.d.ID) {
		t.Error("another member leads")
	}
}

func TestNoBackupWithoutPrimary(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	f.markHasData(t)
	d, _ := f.m.st.DatabaseByID(ctx, f.d.ID)
	f.m.backupTick(ctx, d)
	if _, err := f.m.StartBackup(ctx, d); !errors.Is(err, ErrUnavailable) {
		t.Errorf("manual backup: %v", err)
	}
	if runs, _ := f.m.st.DatabaseBackups(ctx, d.ID, 5); len(runs) != 0 {
		t.Fatalf("backed up without a primary: %+v", runs)
	}
	f.m.setLive(f.mb.ID, &Live{Role: "master"})
	f.m.backupTick(ctx, d)
	if runs, _ := f.m.st.DatabaseBackups(ctx, d.ID, 5); len(runs) != 1 {
		t.Errorf("no backup with a primary: %+v", runs)
	}
}

func (f pgFixture) later(d time.Duration) {
	now := f.m.now().Add(d)
	f.m.now = func() time.Time { return now }
}

// With etcd also gone, an empty member can fail its bootstrap just before a
// surviving one takes over: that is a failover, not data loss.
func TestSurvivorTakingOverLeavesNoMark(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	f.markHasData(t)
	f.bootstrapFails()
	f.m.clearDataMissing(f.d.ID) // the probe saw the survivor lead
	f.later(dataMissingAfter + time.Second)
	f.bootstrapFails()
	events, err := f.m.st.DatabaseEvents(ctx, f.d.ID, 20, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Kind == healthDataMissing {
			t.Errorf("recorded data loss: %+v", e)
		}
	}
	if f.m.dataMissing(f.d.ID) {
		t.Error("marked")
	}
}

// A primary that is another cluster (initialised empty by a container from
// before the protections) must not be backed up: retention would remove the
// real base backups.
func TestForeignClusterIsDataMissing(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	f.markHasData(t)
	old := patroniHTTP.Transport
	t.Cleanup(func() { patroniHTTP.Transport = old })
	sysid := "111"
	patroniHTTP.Transport = etcdFake(func(_, path string) (int, string) {
		if path != "/patroni" {
			return 0, ""
		}
		return 200, `{"state":"running","role":"primary","database_system_identifier":"` + sysid + `"}`
	})
	probe := func() State {
		d, err := f.m.st.DatabaseByID(ctx, f.d.ID)
		if err != nil {
			t.Fatal(err)
		}
		members, err := f.m.st.DatabaseMembers(ctx, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		f.m.probePostgres(ctx, d, parseState(d.State), f.sec, members)
		d, _ = f.m.st.DatabaseByID(ctx, f.d.ID)
		return parseState(d.State)
	}
	if st := probe(); st.SystemID != "111" || f.m.dataMissing(f.d.ID) {
		t.Fatalf("first probe: %+v", st)
	}
	sysid = "222"
	st := probe()
	members, _ := f.m.st.DatabaseMembers(ctx, f.d.ID)
	if st.SystemID != "111" || f.m.pgHasLeader(members) || f.health(t) != healthDataMissing {
		t.Errorf("another cluster accepted: %+v, health %s", st, f.health(t))
	}
	d, _ := f.m.st.DatabaseByID(ctx, f.d.ID)
	if _, err := f.m.StartBackup(ctx, d); !errors.Is(err, ErrUnavailable) {
		t.Errorf("backup of another cluster: %v", err)
	}
	sysid = "111"
	probe()
	if f.m.dataMissing(f.d.ID) {
		t.Error("the real data is back")
	}
}
