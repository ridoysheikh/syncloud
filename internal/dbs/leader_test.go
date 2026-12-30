package dbs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func testVIP(i int) string { return fmt.Sprintf("10.92.0.%d", i) }

// ports returns the database's read-write and read-only virtual ports.
func vports(t *testing.T, f pgFixture) (rw, ro *agentv1.VirtualPort) {
	t.Helper()
	svcs, _ := f.m.Directory(context.Background(), testVIP, store.IndexPool{Min: 1, Max: 200}, time.Hour)
	if len(svcs) != 2 {
		t.Fatalf("%d virtual services", len(svcs))
	}
	return svcs[0].Ports[0], svcs[1].Ports[0]
}

func secondMember(t *testing.T, f pgFixture) {
	t.Helper()
	mb := f.addMember(t, MemberPrefix+"2", 1)
	mb.IP = "10.0.0.2"
	if err := f.m.st.UpdateDatabaseMember(context.Background(), mb, f.now); err != nil {
		t.Fatal(err)
	}
}

// With a replica, the nodes get what they need to find the primary themselves
// while the controller is away.
func TestDirectoryLetsAgentsFindThePrimary(t *testing.T) {
	f := newPgFixture(t)
	if rw, ro := vports(t, f); rw.Leader != nil || ro.Leader != nil {
		t.Errorf("one member: nothing to choose, got %v %v", rw.Leader, ro.Leader)
	}
	secondMember(t, f)
	rw, ro := vports(t, f)
	want := []string{"10.0.0.1:8008", "10.0.0.2:8008"}
	for _, p := range []*agentv1.VirtualPort{rw, ro} {
		got := slices.Clone(p.GetLeader().GetMembers())
		slices.Sort(got)
		if p.GetLeader().GetKind() != "patroni" || !slices.Equal(got, want) || p.GetLeader().GetPassword() != "" {
			t.Errorf("leader check: %v", p.GetLeader())
		}
	}
	if rw.Replicas || !ro.Replicas {
		t.Errorf("replicas: read-write %v, read-only %v", rw.Replicas, ro.Replicas)
	}
}

// Public endpoints go through the database's own address, so they follow a
// failover without the controller too.
func TestPublicRouteUsesTheVIP(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	secondMember(t, f)
	b, _ := json.Marshal(Network{Public: store.DatabasePublic{Enabled: true, Port: 21000, ReadPort: 21001, Allow: []string{"0.0.0.0/0"}}})
	if err := f.m.st.SetDatabaseNetwork(ctx, f.d.ID, string(b), f.now); err != nil {
		t.Fatal(err)
	}
	rw, _ := vports(t, f) // allocates the addresses
	servers := func() (rw, ro []string) {
		for _, r := range f.m.PublicRoutes(ctx, "") {
			switch r.Port {
			case 21000:
				rw = r.Servers
			case 21001:
				ro = r.Servers
			}
		}
		return rw, ro
	}
	// No private network on the controller: the members, as before.
	if w, _ := servers(); !slices.Equal(w, []string{"10.0.0.1:5432"}) {
		t.Errorf("without a mesh: %v", w)
	}
	f.m.VIP = func(i int) (string, bool) { return testVIP(i), true }
	d, _ := f.m.st.DatabaseByID(ctx, f.d.ID)
	w, r := servers()
	if !slices.Equal(w, []string{testVIP(d.VIPRW) + ":" + fmt.Sprint(rw.Port)}) || !slices.Equal(r, []string{testVIP(d.VIPRO) + ":" + fmt.Sprint(rw.Port)}) {
		t.Errorf("servers %v and %v", w, r)
	}
}

func TestLeaderCheckPasswordIsItsOwn(t *testing.T) {
	a, b := leaderPassword(Secrets{AdminPassword: "one"}), leaderPassword(Secrets{AdminPassword: "two"})
	if a == b || a == "one" || len(a) < 32 {
		t.Errorf("passwords %q %q", a, b)
	}
}
