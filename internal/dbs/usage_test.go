package dbs

import (
	"context"
	"fmt"
	"testing"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/metrics"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func runMembers(t *testing.T, m *Manager, databaseID string) []store.DatabaseMember {
	t.Helper()
	ctx := context.Background()
	// A primary and one replica, as the reconciler would have made them.
	for ordinal := range 2 {
		mb := store.DatabaseMember{ID: fmt.Sprintf("%s%d", MemberPrefix, ordinal), DatabaseID: databaseID, Kind: KindData,
			Ordinal: ordinal, NodeID: "node_1", State: store.TaskPending, CreatedAt: m.now()}
		if err := m.st.CreateDatabaseMember(ctx, mb); err != nil {
			t.Fatal(err)
		}
	}
	members, err := m.st.DatabaseMembers(ctx, databaseID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range members {
		members[i].State, members[i].IP = store.TaskRunning, "10.0.0.1"
		if err := m.st.UpdateDatabaseMember(ctx, members[i], m.now()); err != nil {
			t.Fatal(err)
		}
	}
	return members
}

// A PostgreSQL database reports what it uses, like a Valkey one: the list
// showed zero for every PostgreSQL database.
func TestPostgresUsage(t *testing.T) {
	ctx := context.Background()
	m, now := testManager(t, true)
	v, err := m.Create(ctx, CreateRequest{Name: "orders", Engine: EnginePostgres, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	members := runMembers(t, m, v.ID)
	var leader string
	for _, mb := range members {
		if mb.Kind == KindData && mb.Ordinal == 0 {
			leader = mb.ID
		}
	}
	m.setLive(leader, &Live{At: now, Role: "master", PG: &PGStats{Connections: 7, Active: 2, MaxConnections: 100,
		QPS: 12.5, TPS: 4, HitRate: 99, SizeBytes: 5 << 20, UptimeSeconds: 60}})
	m.Containers = func(id string) (*agentv1.TaskMetrics, bool) {
		return &agentv1.TaskMetrics{TaskId: id, MemoryBytes: 64 << 20, CpuPercent: 10}, true
	}
	m.Rates = func(string) metrics.Rates { return metrics.Rates{NetIn: 100, NetOut: 300} }

	d, err := m.st.DatabaseByID(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := m.View(ctx, d)
	n := float64(len(members))
	want := Usage{UsedMemoryBytes: 64 << 20, MaxMemoryBytes: int64(got.State.MemoryMiB) << 20, CPUPercent: 10 * n,
		Clients: 7, ActiveClients: 2, MaxClients: 100, OpsPerSec: 12.5, TxPerSec: 4, HitRate: 99,
		SizeBytes: 5 << 20, UptimeSeconds: 60, NetInPerSec: 100 * n, NetOutPerSec: 300 * n}
	if got.Usage != want {
		t.Fatalf("usage = %+v\nwant    %+v", got.Usage, want)
	}
}

// Queries and transactions are rates between two probes of the counters.
func TestPostgresRates(t *testing.T) {
	at := time.Unix(1000, 0)
	prev := &PGStats{At: at, Queries: 100, Tx: 50, BlocksHit: 900, BlocksRead: 100}
	cur := &PGStats{At: at.Add(5 * time.Second), Queries: 150, Tx: 60, BlocksHit: 1890, BlocksRead: 110}
	cur.rates(prev)
	if cur.QPS != 10 || cur.TPS != 2 || cur.HitRate != 99 {
		t.Fatalf("qps %v tps %v hit %v", cur.QPS, cur.TPS, cur.HitRate)
	}
	// A reset or a new leader: counters start over, never a negative rate.
	again := &PGStats{At: at.Add(10 * time.Second), Queries: 1, Tx: 1}
	again.rates(cur)
	if again.QPS != 0 || again.TPS != 0 || again.HitRate != -1 {
		t.Fatalf("after a reset: %+v", again)
	}
}
