package dbs

import (
	"context"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

func TestMemoryMode(t *testing.T) {
	for in, want := range map[string]string{"": "", "shared": "", "reserved": "reserved"} {
		for _, engine := range []string{EngineValkey, EnginePostgres} {
			s := Spec{MemoryMode: in}
			s.ForEngine(engine)
			if err := s.Normalize(); err != nil || s.MemoryMode != want {
				t.Errorf("%s %q: %q %v", engine, in, s.MemoryMode, err)
			}
		}
	}
	s := Spec{MemoryMode: "pinned"}
	if err := s.Normalize(); err == nil {
		t.Error("accepted an unknown memory mode")
	}
}

// An update that says nothing about the memory mode keeps it: the dashboard
// and older clients rebuild the spec.
func TestUpdateKeepsMemoryMode(t *testing.T) {
	ctx := context.Background()
	m, _ := testManager(t, true)
	v, err := m.Create(ctx, CreateRequest{Name: "cache", Engine: EngineValkey, Actor: "test", Spec: Spec{MemoryMode: "reserved"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ send, want string }{{"", "reserved"}, {"shared", ""}, {"", ""}, {"reserved", "reserved"}} {
		spec := v.Spec
		spec.MemoryMode = c.send
		if v, err = m.Update(ctx, v.ID, spec, "test"); err != nil {
			t.Fatal(err)
		}
		if v.Spec.MemoryMode != c.want {
			t.Fatalf("after sending %q: %q, want %q", c.send, v.Spec.MemoryMode, c.want)
		}
	}
}

// What the scheduler sees: a shared member is only expected to use its
// memory; a reserved one sets it aside.
func TestUsageByMemoryMode(t *testing.T) {
	ctx := context.Background()
	for mode, reserved := range map[string]bool{"": false, "reserved": true} {
		m, now := testManager(t, true)
		v, err := m.Create(ctx, CreateRequest{Name: "cache", Engine: EngineValkey, Actor: "test",
			Spec: Spec{MemoryMode: mode, Memory: Range{Min: 1000}}})
		if err != nil {
			t.Fatal(err)
		}
		for i, state := range []string{store.TaskRunning, store.TaskPending} {
			mb := store.DatabaseMember{ID: MemberPrefix + state, DatabaseID: v.ID, Kind: KindData, Ordinal: i, NodeID: "node_1", Desired: "running", State: store.TaskPending, CreatedAt: now}
			if err := m.st.CreateDatabaseMember(ctx, mb); err != nil {
				t.Fatal(err)
			}
			mb.State = state
			if err := m.st.UpdateDatabaseMember(ctx, mb, now); err != nil {
				t.Fatal(err)
			}
		}
		size := reservation(1000)
		want := workload.Usage{CPU: 0.2, Expected: 2 * size, Starting: size, Count: 2}
		if reserved {
			want.Reserved = 2 * size
		}
		if got := m.Usage(ctx)["node_1"]; got != want {
			t.Errorf("%q: %+v, want %+v", mode, got, want)
		}

		spec, _ := parseSpec(m.mustSpec(t, v.ID))
		ts := m.taskSpec(store.Database{ID: v.ID, Name: "cache", Engine: EngineValkey, Version: DefaultVersion}, spec, State{MemoryMiB: 1000, LimitMiB: 1000}, Secrets{}, store.DatabaseMember{ID: "x", Kind: KindData})
		if got := ts.GetMemoryReservationBytes() > 0; got != reserved {
			t.Errorf("%q: container reservation %d", mode, ts.GetMemoryReservationBytes())
		}
		other := spec
		other.MemoryMode = map[string]string{"": "reserved", "reserved": ""}[mode]
		ts2 := m.taskSpec(store.Database{ID: v.ID, Name: "cache", Engine: EngineValkey, Version: DefaultVersion}, other, State{MemoryMiB: 1000, LimitMiB: 1000}, Secrets{}, store.DatabaseMember{ID: "x", Kind: KindData})
		if specHash(ts) != specHash(ts2) {
			t.Error("changing the memory mode would restart members")
		}
	}
}

func (m *Manager) mustSpec(t *testing.T, id string) string {
	t.Helper()
	d, err := m.st.DatabaseByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return d.Spec
}

// Memory autoscaling goes by what the node really has free.
func TestRoomGoesByRealUse(t *testing.T) {
	ctx := context.Background()
	m, _ := testManager(t, true)
	m.wl = workload.NewManager(m.st, nil, m.nodes, nil, m.bus, m.log)
	m.wl.ExtraUsage = func(context.Context) map[string]workload.Usage {
		return map[string]workload.Usage{"node_1": {Expected: 7000, Count: 14}} // idle shared databases
	}
	m.nodes.Connected(ctx, "node_1", nodes.Info{CPUCores: 4, MemoryBytes: 8 << 30, DockerVersion: "29"})
	used := func(mib int) {
		m.nodes.Heartbeat(ctx, "node_1", nodes.Metrics{MemoryUsedBytes: uint64(mib) << 20, MemoryTotalBytes: 8 << 30})
	}
	used(1024)
	if why := m.room(ctx, []string{"node_1"}, 2048); why != "" {
		t.Errorf("idle node: %s", why)
	}
	used(6500)
	if why := m.room(ctx, []string{"node_1"}, 2048); why == "" {
		t.Error("a full node had room")
	}
}
