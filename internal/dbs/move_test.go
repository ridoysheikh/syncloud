package dbs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// fakeAdmin answers a move's questions about a PostgreSQL primary.
type fakeAdmin struct {
	m        *Manager
	id       string
	t        *testing.T
	roles    []string
	calls    []string
	archived []string // last archived file, one per question
	replayed string
	current  string
}

func (f *fakeAdmin) Current(context.Context) (string, error) { return f.current, nil }

func (f *fakeAdmin) LoginRoles(context.Context) ([]string, error) { return slices.Clone(f.roles), nil }
func (f *fakeAdmin) SetLogin(ctx context.Context, role string, on bool) error {
	if !on {
		// What was changed must be known before it is changed.
		raw, ok, _ := f.m.st.GetSetting(ctx, frozenKey(f.id))
		if !ok || !strings.Contains(raw, role) {
			f.t.Errorf("%s was stopped before it was recorded (%q)", role, raw)
		}
		f.calls = append(f.calls, "nologin "+role)
		return nil
	}
	f.calls = append(f.calls, "login "+role)
	return nil
}
func (f *fakeAdmin) EndSessions(context.Context) error {
	f.calls = append(f.calls, "end sessions")
	return nil
}
func (f *fakeAdmin) Position(context.Context) (string, string, error) {
	f.calls = append(f.calls, "position")
	return "0/3000148", "000000010000000000000003", nil
}
func (f *fakeAdmin) SwitchWAL(context.Context) error {
	f.calls = append(f.calls, "switch")
	return nil
}
func (f *fakeAdmin) Archived(context.Context) (string, error) {
	f.calls = append(f.calls, "archived?")
	if len(f.archived) == 0 {
		return "", nil
	}
	v := f.archived[0]
	if len(f.archived) > 1 {
		f.archived = f.archived[1:]
	}
	return v, nil
}
func (f *fakeAdmin) ReplayedTo(context.Context) (string, error) { return f.replayed, nil }
func (f *fakeAdmin) Close()                                     {}

func withAdmin(t *testing.T, f pgFixture) *fakeAdmin {
	a := &fakeAdmin{t: t, m: f.m, id: f.d.ID, roles: []string{"app", "reporting"}}
	f.m.pgAdminFn = func(context.Context, store.Database) (pgAdmin, error) { return a, nil }
	f.m.movePoll, f.m.archiveWait = time.Millisecond, 200*time.Millisecond
	return a
}

func TestFreezePostgres(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	a := withAdmin(t, f)
	// A backup history file sorts after its segment but is not the segment.
	a.archived = []string{"000000010000000000000002", "000000010000000000000003.00000028.backup", "000000010000000000000003"}
	p, err := f.m.Freeze(ctx, f.d.ID)
	if err != nil || p.LSN != "0/3000148" {
		t.Fatalf("freeze: %+v %v", p, err)
	}
	want := []string{"nologin app", "nologin reporting", "end sessions", "position", "switch", "archived?", "archived?", "archived?"}
	if !slices.Equal(a.calls, want) {
		t.Errorf("calls\n got %v\nwant %v", a.calls, want)
	}
}

func TestFreezeNeedsTheArchive(t *testing.T) {
	f := bootstrapped(t)
	a := withAdmin(t, f)
	a.archived = []string{"000000010000000000000002"}
	_, err := f.m.Freeze(context.Background(), f.d.ID)
	if err == nil || !strings.Contains(err.Error(), "archive") {
		t.Fatalf("freeze without an archived segment: %v", err)
	}
}

// A second freeze finds no login roles left; the first record must stand.
func TestFreezeAgainKeepsTheRoles(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	a := withAdmin(t, f)
	a.archived = []string{"000000010000000000000003"}
	if _, err := f.m.Freeze(ctx, f.d.ID); err != nil {
		t.Fatal(err)
	}
	a.roles = nil
	if _, err := f.m.Freeze(ctx, f.d.ID); err != nil {
		t.Fatal(err)
	}
	a.calls = nil
	f.m.thaw(ctx, f.d)
	if !slices.Equal(a.calls, []string{"login app", "login reporting"}) {
		t.Errorf("calls %v", a.calls)
	}
}

func TestThawHeld(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	a := withAdmin(t, f)
	f.m.thaw(ctx, f.d)
	if len(a.calls) != 0 {
		t.Errorf("nothing was frozen: %v", a.calls)
	}
	a.archived = []string{"000000010000000000000003"}
	if _, err := f.m.Freeze(ctx, f.d.ID); err != nil {
		t.Fatal(err)
	}
	a.calls = nil
	held := true
	f.m.Thaw = func(string) bool { return !held }
	f.m.thaw(ctx, f.d)
	if len(a.calls) != 0 {
		t.Errorf("thawed while held: %v", a.calls)
	}
	held = false
	f.m.thaw(ctx, f.d)
	f.m.thaw(ctx, f.d) // once
	if !slices.Equal(a.calls, []string{"login app", "login reporting"}) {
		t.Errorf("calls %v", a.calls)
	}
}

// moveFixture: the database's primary is on node_1 (the controller's) and a
// replica on node_2.
func moveFixture(t *testing.T) (pgFixture, store.DatabaseMember) {
	t.Helper()
	ctx := context.Background()
	f := bootstrapped(t)
	f.m.nodes.Added(store.Node{ID: "node_2", Name: "w1", Status: store.NodeReady, StatusAt: time.Now()})
	f.m.nodes.Connected(ctx, "node_2", nodes.Info{})
	f.st.Replicas = 1
	if err := f.m.st.SetDatabaseState(ctx, f.d.ID, encode(f.st)); err != nil {
		t.Fatal(err)
	}
	replica := f.onNode(t, MemberPrefix+"2", "node_2", 1)
	replica.State, replica.IP = store.TaskRunning, "10.0.0.2"
	if err := f.m.st.UpdateDatabaseMember(ctx, replica, f.now); err != nil {
		t.Fatal(err)
	}
	f.m.setLive(f.mb.ID, &Live{At: f.now, Role: "master"})
	f.m.setLive(replica.ID, &Live{At: f.now, Role: "slave", LinkUp: true})
	return f, replica
}

func moveOf(t *testing.T, m *Manager, id string) MoveDatabase {
	t.Helper()
	all, err := m.MoveList(context.Background(), "node_1")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(d MoveDatabase) bool { return d.ID == id })
	if i < 0 {
		t.Fatalf("not listed: %+v", all)
	}
	return all[i]
}

func TestMoveList(t *testing.T) {
	ctx := context.Background()
	f, replica := moveFixture(t)
	d := moveOf(t, f.m, f.d.ID)
	if !d.Here || !d.CanSwitch || d.Cache || d.Primary != 0 || d.Health != "healthy" || len(d.Hosts) != 2 {
		t.Errorf("a primary here with a streaming replica elsewhere: %+v", d)
	}
	f.m.setLive(replica.ID, &Live{At: f.now, Role: "slave", LinkUp: false})
	if d := moveOf(t, f.m, f.d.ID); !d.Here || d.CanSwitch {
		t.Errorf("a replica that does not stream cannot take over: %+v", d)
	}
	f.st.Primary = 1
	if err := f.m.st.SetDatabaseState(ctx, f.d.ID, encode(f.st)); err != nil {
		t.Fatal(err)
	}
	if d := moveOf(t, f.m, f.d.ID); d.Here || d.CanSwitch {
		t.Errorf("a primary elsewhere stays: %+v", d)
	}
	v, err := f.m.Create(ctx, CreateRequest{Name: "sessions", Engine: EngineValkey, Actor: "test", Spec: Spec{Persistence: "none"}})
	if err != nil {
		t.Fatal(err)
	}
	mb := store.DatabaseMember{ID: MemberPrefix + "9", DatabaseID: v.ID, Kind: KindData, NodeID: "node_1", Desired: "running", State: store.TaskRunning, CreatedAt: f.now}
	if err := f.m.st.CreateDatabaseMember(ctx, mb); err != nil {
		t.Fatal(err)
	}
	if d := moveOf(t, f.m, v.ID); !d.Cache || !d.Here {
		t.Errorf("a cache: %+v", d)
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSwitchAwayPostgres(t *testing.T) {
	ctx := context.Background()
	f, replica := moveFixture(t)
	f.m.movePoll = time.Millisecond
	var asked map[string]string
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = transport(func(r *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			return nil, err
		}
		// Patroni hands over; the next probe sees it.
		st := f.st
		st.Primary = 1
		if err := f.m.st.SetDatabaseState(ctx, f.d.ID, encode(st)); err != nil {
			return nil, err
		}
		f.m.setLive(replica.ID, &Live{At: f.now, Role: "master"})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	if err := f.m.SwitchAway(ctx, f.d.ID, "node_1"); err != nil {
		t.Fatal(err)
	}
	if asked["leader"] != memberName(f.mb) || asked["candidate"] != memberName(replica) {
		t.Errorf("asked %v", asked)
	}
}

func TestStopMembersKeepsVolumes(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	f.m.movePoll, f.m.stopWait = time.Millisecond, 20*time.Millisecond
	if err := f.m.StopMembers(ctx, f.d.ID); err == nil {
		t.Fatal("a member that keeps running was taken as stopped")
	}
	done := make(chan error, 1)
	f.m.stopWait = 5 * time.Second
	go func() { done <- f.m.StopMembers(ctx, f.d.ID) }()
	time.Sleep(10 * time.Millisecond)
	f.m.onTaskStatus(store.Node{ID: "node_1"}, &agentv1.TaskStatus{TaskId: f.mb.ID, State: agentv1.TaskState_TASK_STATE_REMOVED})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mb, err := f.m.st.DatabaseMemberByID(ctx, f.mb.ID)
	if err != nil || mb.SpecHash != "" {
		t.Errorf("the member is kept, to be sent again: %+v %v", mb, err)
	}
	if orphans, _ := f.m.st.NodeDatabaseOrphans(ctx, "node_1"); len(orphans) != 0 {
		t.Errorf("volumes marked for removal: %+v", orphans)
	}
}

func TestReachedPostgres(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		restored, final string
		ok              bool
	}{
		{"0/3000148", "0/3000148", true},
		{"0/4000000", "0/3000148", true},
		{"0/3000000", "0/3000148", false},
		{"1/0", "0/FF000000", true},
		{"0/FF000000", "1/0", false},
		{"", "0/3000148", false},
		{"0/3000148", "", false},
	} {
		f := bootstrapped(t)
		a := withAdmin(t, f)
		a.replayed = c.restored
		err := f.m.Reached(ctx, f.d.ID, Position{LSN: c.final})
		if (err == nil) != c.ok {
			t.Errorf("restored %q, final %q: %v", c.restored, c.final, err)
		}
	}
	// What the rebuild recorded counts after the server forgot it.
	f := bootstrapped(t)
	withAdmin(t, f)
	rec := rebuildRecord{Gen: 2, Rebuild: &RebuildState{Done: true, RecoveredLSN: "0/5000000"}}
	if err := f.m.st.SetDatabaseRebuild(ctx, f.d.ID, encode(rec)); err != nil {
		t.Fatal(err)
	}
	if err := f.m.Reached(ctx, f.d.ID, Position{LSN: "0/3000148"}); err != nil {
		t.Error(err)
	}
}

func TestReachedValkey(t *testing.T) {
	ctx := context.Background()
	m, _ := testManager(t, true)
	v, err := m.Create(ctx, CreateRequest{Name: "kv", Engine: EngineValkey, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	p := Position{Snapshot: "snap-20261129T100000Z.svk"}
	if err := m.Reached(ctx, v.ID, p); err == nil {
		t.Error("nothing was loaded")
	}
	for _, c := range []struct {
		r  SnapshotRestoreState
		ok bool
	}{
		{SnapshotRestoreState{Name: p.Snapshot, Done: false}, false},
		{SnapshotRestoreState{Name: "snap-20261129T090000Z.svk", Done: true}, false},
		{SnapshotRestoreState{Name: p.Snapshot, Done: true}, true},
	} {
		if err := m.updateSnapRecord(ctx, v.ID, func(r *snapRecord) { r.Restore = &c.r }); err != nil {
			t.Fatal(err)
		}
		if err := m.Reached(ctx, v.ID, p); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.r, err)
		}
	}
}

func TestUsedBy(t *testing.T) {
	d := RecoveryDatabase{EnvironmentID: "env_1", Hosts: []string{"orders.production.shop.internal"}}
	if !UsedBy(d, "env_1", nil) || !UsedBy(d, "env_2", []string{"postgres://app@orders.production.shop.internal/app"}) ||
		UsedBy(d, "env_2", []string{"postgres://elsewhere"}) || UsedBy(RecoveryDatabase{}, "", []string{"x"}) {
		t.Error("a service uses a database of its environment, or one its variables name")
	}
}
