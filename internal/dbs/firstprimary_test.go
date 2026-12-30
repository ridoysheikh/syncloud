package dbs

import (
	"context"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/topology"
)

// Whichever member of a new PostgreSQL cluster starts first becomes its
// primary. The home region's go first, so that the primary is there.
func TestOnlyTheHomeRegionStartsANewCluster(t *testing.T) {
	for _, tc := range []struct {
		name        string
		homeNode    string // where the second member stands
		initialized bool
		age         time.Duration
		far         bool // whether the member outside home is sent
	}{
		{"new cluster: the far member waits", "eu", false, 0, false},
		{"once a primary has run, it starts", "eu", true, 0, true},
		{"home never comes up: not for ever", "eu", false, 11 * time.Minute, true},
		{"nobody at home: nothing to wait for", "us", false, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newPgFixture(t)
			f.m.nodes.Added(store.Node{ID: "node_2", Name: "w2", Status: store.NodeReady, StatusAt: f.now})
			f.m.nodes.SetPlace(ctx, "node_1", topology.Place{Region: "us"})
			f.m.nodes.SetPlace(ctx, "node_2", topology.Place{Region: tc.homeNode})
			f.spec.HomeRegion = "eu"
			far := f.mb
			home := store.DatabaseMember{ID: MemberPrefix + "2", DatabaseID: f.d.ID, Kind: KindData, Ordinal: 1, NodeID: "node_2",
				Desired: "running", State: store.TaskPending, CreatedAt: f.now}
			if err := f.m.st.CreateDatabaseMember(ctx, home); err != nil {
				t.Fatal(err)
			}
			st := f.st
			st.Initialized = tc.initialized
			far.CreatedAt, home.CreatedAt = f.now.Add(-tc.age), f.now.Add(-tc.age)
			sent := func(mb store.DatabaseMember) bool {
				mb.SpecHash = ""
				f.m.send(ctx, f.d, f.spec, st, f.sec, &mb)
				return mb.SpecHash != ""
			}
			if !sent(home) {
				t.Error("the second member was not sent")
			}
			if got := sent(far); got != tc.far {
				t.Errorf("the member in us sent: %v, want %v", got, tc.far)
			}
		})
	}
}
