package dbs

import (
	"context"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// After a loss, an etcd whose quorum cannot come back is started anew: it
// holds nothing that cannot be made again, and without it no PostgreSQL
// database can be recovered.
func TestResetLostEtcd(t *testing.T) {
	ctx := context.Background()
	set := func(ids ...string) map[string]bool {
		out := map[string]bool{}
		for _, id := range ids {
			out[id] = true
		}
		return out
	}
	vols := func(nodes map[string][]int) map[string]map[string]bool {
		out := map[string]map[string]bool{}
		for n, ords := range nodes {
			out[n] = map[string]bool{}
			for _, o := range ords {
				out[n][etcdVolume(o)] = true
			}
		}
		return out
	}
	for name, c := range map[string]struct {
		members []string // node of member 0, 1, …
		nodes   NodeReport
		healthy bool
		fresh   bool // created during the recovery
		reset   bool
	}{
		"the only member's node is gone":   {[]string{"w1"}, NodeReport{Connected: set("ctl"), Gone: set("w1")}, false, false, true},
		"its node may still come":          {[]string{"w1"}, NodeReport{Connected: set("ctl")}, false, false, false},
		"its node came without the data":   {[]string{"ctl"}, NodeReport{Connected: set("ctl"), Volumes: vols(map[string][]int{"ctl": {}})}, false, false, true},
		"its node came with the data":      {[]string{"w1"}, NodeReport{Connected: set("w1"), Volumes: vols(map[string][]int{"w1": {0}})}, false, false, false},
		"an agent that cannot say":         {[]string{"w1"}, NodeReport{Connected: set("w1")}, false, false, false},
		"a quorum survives":                {[]string{"ctl", "w1", "w2"}, NodeReport{Connected: set("ctl", "w1", "w2"), Volumes: vols(map[string][]int{"ctl": {}, "w1": {1}, "w2": {2}})}, false, false, false},
		"a quorum may still come":          {[]string{"ctl", "w1", "w2"}, NodeReport{Connected: set("ctl", "w1"), Volumes: vols(map[string][]int{"ctl": {}, "w1": {1}})}, false, false, false},
		"no quorum can come":               {[]string{"ctl", "w1", "w2"}, NodeReport{Connected: set("ctl", "w1"), Gone: set("w2"), Volumes: vols(map[string][]int{"ctl": {}, "w1": {1}})}, false, false, true},
		"it answers":                       {[]string{"w1"}, NodeReport{Connected: set("ctl"), Gone: set("w1")}, true, false, false},
		"members made during the recovery": {[]string{"ctl"}, NodeReport{Connected: set("ctl"), Volumes: vols(map[string][]int{"ctl": {}})}, false, true, false},
		"no node has connected yet":        {[]string{"w1"}, NodeReport{Gone: set("w1")}, false, false, false},
	} {
		m, now := testManager(t, true)
		since := now.Add(-time.Minute)
		created := now.Add(-time.Hour)
		if c.fresh {
			created = now
		}
		for i, node := range c.members {
			mb := store.EtcdMember{ID: EtcdPrefix + string(rune('a'+i)), Ordinal: i, NodeID: node, State: store.TaskPending,
				Cluster: "e0=" + etcdPeerURL(0), NewCluster: i == 0, CreatedAt: created}
			if err := m.st.CreateEtcdMember(ctx, mb); err != nil {
				t.Fatal(err)
			}
		}
		m.etcdUp = c.healthy
		reset, err := m.ResetLostEtcd(ctx, c.nodes, since)
		left, _ := m.st.EtcdMembers(ctx)
		if err != nil || reset != c.reset || (c.reset && len(left) != 0) || (!c.reset && len(left) != len(c.members)) {
			t.Errorf("%s: reset %v (%v), %d members left", name, reset, err, len(left))
		}
	}
}
