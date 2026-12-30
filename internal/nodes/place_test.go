package nodes

import (
	"context"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/topology"
)

// A node's place: set by hand, else its pool's, else what its provider says.
func TestNodePlace(t *testing.T) {
	ctx := context.Background()
	f := newOutage(t, 1)
	const w1 = "node_w1"
	want := func(step string, p topology.Place) {
		t.Helper()
		v, _ := f.r.Get(w1)
		if (topology.Place{Region: v.Region, Zone: v.Zone}) != p {
			t.Errorf("%s: %s/%s, want %+v", step, v.Region, v.Zone, p)
		}
	}
	want("unknown", topology.Place{})
	f.r.Connected(ctx, w1, Info{Region: "eu-central", Zone: "fsn1-dc14", Provider: "hetzner"})
	want("detected", topology.Place{Region: "eu-central", Zone: "fsn1-dc14"})

	f.r.SetPool(ctx, w1, "pool_1", false)
	f.r.SetPoolPlace("pool_1", topology.Place{Region: "europe"})
	want("the pool's", topology.Place{Region: "europe"})

	if err := f.st.SetNodePlace(ctx, w1, "eu", "rack-2"); err != nil {
		t.Fatal(err)
	}
	f.r.SetPlace(ctx, w1, topology.Place{Region: "eu", Zone: "rack-2"})
	want("by hand", topology.Place{Region: "eu", Zone: "rack-2"})

	f.load()                              // a controller restart keeps what was set and what was detected
	f.r.SetPool(ctx, w1, "pool_1", false) // membership is stored by the API
	f.r.SetPoolPlace("pool_1", topology.Place{Region: "europe"})
	want("after a restart", topology.Place{Region: "eu", Zone: "rack-2"})
	f.r.SetPlace(ctx, w1, topology.Place{})
	want("cleared by hand", topology.Place{Region: "europe"})
	f.r.SetPoolPlace("pool_1", topology.Place{})
	want("pool cleared", topology.Place{Region: "eu-central", Zone: "fsn1-dc14"})
}
