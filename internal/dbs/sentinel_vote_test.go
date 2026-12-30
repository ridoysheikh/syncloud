package dbs

import (
	"context"
	"fmt"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// The primary is what most sentinels say, not what the first one says: one
// that was cut off still names the old primary for a while.
func TestMostSentinelsNameThePrimary(t *testing.T) {
	for _, tc := range []struct {
		name  string
		votes []int // the primary each sentinel names, -1: no answer
		want  int
	}{
		{"the first one is behind", []int{0, 1, 1}, 1},
		{"the first one is ahead on its own", []int{1, 0, 0}, 0},
		{"all agree", []int{1, 1, 1}, 1},
		{"a tie keeps the present primary", []int{1, 0, -1}, 0},
		{"the only answer counts", []int{-1, -1, 1}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			m, now := testManager(t, true)
			v, err := m.Create(ctx, CreateRequest{Name: "kv", Engine: EngineValkey, Actor: "test", Spec: Spec{Replicas: Range{Min: 1, Max: 1}}})
			if err != nil {
				t.Fatal(err)
			}
			d, err := m.st.DatabaseByID(ctx, v.ID)
			if err != nil {
				t.Fatal(err)
			}
			add := func(id, kind string, ordinal int) {
				mb := store.DatabaseMember{ID: id, DatabaseID: d.ID, Kind: kind, Ordinal: ordinal, NodeID: "node_1",
					Desired: "running", State: store.TaskPending, CreatedAt: now}
				if err := m.st.CreateDatabaseMember(ctx, mb); err != nil {
					t.Fatal(err)
				}
				mb.State, mb.IP = store.TaskRunning, "127.0.0.1"
				if err := m.st.UpdateDatabaseMember(ctx, mb, now); err != nil {
					t.Fatal(err)
				}
			}
			add("db_m0", KindData, 0)
			add("db_m1", KindData, 1)
			h := heard{sentinels: map[string]sentinelView{}, noSentinel: map[string]error{}}
			for i, p := range tc.votes {
				id := fmt.Sprintf("db_s%d", i)
				add(id, KindSentinel, i)
				if p < 0 {
					h.noSentinel[id] = context.DeadlineExceeded
					continue
				}
				h.sentinels[id] = sentinelView{Primary: fmt.Sprintf("m%d.%s", p, Host(d))}
			}
			m.read(ctx, d, h)
			d, err = m.st.DatabaseByID(ctx, d.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got := parseState(d.State).Primary; got != tc.want {
				t.Errorf("primary is m%d, want m%d", got, tc.want)
			}
		})
	}
}
