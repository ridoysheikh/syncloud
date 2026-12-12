package dbs

import (
	"context"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/system"
)

// The PostgreSQL images moved from the built-in registry to Docker Hub with
// the same builds in them. A member made under the old name keeps running:
// only its recorded spec hash changes. One made from anything else is sent
// the new spec as usual.
var imageMoveCases = []struct {
	name, was string
	resent    bool
}{
	{"the same build under its former name", "@registry/syncloud-system/postgres:18-r4", false},
	{"an older build", "@registry/syncloud-system/postgres:18-r3", true},
}

func TestDatabaseMemberKeepsRunningWhenItsImageMoves(t *testing.T) {
	for _, c := range imageMoveCases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			f := newPgFixture(t)
			f.m.etcdUsers[f.d.ID] = true
			then := f.now.Add(-time.Minute)

			f.m.PostgresImages = map[string]string{"17": c.was, "18": c.was}
			mb := f.mb
			mb.SpecHash = specHash(f.m.taskSpec(f.d, f.spec, f.st, f.sec, mb))
			if err := f.m.st.UpdateDatabaseMember(ctx, mb, then); err != nil {
				t.Fatal(err)
			}

			f.m.PostgresImages = system.PostgresImages
			f.m.reconcile(ctx, f.d.ID)

			members, err := f.m.st.DatabaseMembers(ctx, f.d.ID)
			if err != nil || len(members) != 1 {
				t.Fatalf("members: %v %v", members, err)
			}
			got := members[0]
			if want := specHash(f.m.taskSpec(f.d, f.spec, f.st, f.sec, got)); got.SpecHash != want {
				t.Errorf("recorded hash %s, want the new name's %s", got.SpecHash, want)
			}
			if resent := !got.UpdatedAt.Equal(then); resent != c.resent {
				t.Errorf("resent = %v, want %v", resent, c.resent)
			}
		})
	}
}

func TestEtcdMemberKeepsRunningWhenItsImageMoves(t *testing.T) {
	for _, c := range imageMoveCases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			m, now := testManager(t, true)
			then := now.Add(-time.Minute)
			mb := store.EtcdMember{ID: EtcdPrefix + "1", NodeID: "node_1", State: store.TaskPending,
				Cluster: "e0=" + etcdPeerURL(0), NewCluster: true, CreatedAt: then}
			if err := m.st.CreateEtcdMember(ctx, mb); err != nil {
				t.Fatal(err)
			}
			m.PostgresImages = map[string]string{pgDefaultVersion: c.was}
			mb.State, mb.SpecHash = store.TaskRunning, specHash(m.etcdSpec(mb))
			if err := m.st.UpdateEtcdMember(ctx, mb, then); err != nil {
				t.Fatal(err)
			}

			m.PostgresImages = system.PostgresImages
			m.reconcileEtcd(ctx)

			got, err := m.st.EtcdMemberByID(ctx, mb.ID)
			if err != nil {
				t.Fatal(err)
			}
			if want := specHash(m.etcdSpec(got)); got.SpecHash != want {
				t.Errorf("recorded hash %s, want the new name's %s", got.SpecHash, want)
			}
			if resent := !got.UpdatedAt.Equal(then); resent != c.resent {
				t.Errorf("resent = %v, want %v", resent, c.resent)
			}
		})
	}
}
