package ingress

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

func link(t *testing.T, st *store.Store, id, ip, project string) {
	t.Helper()
	ctx := context.Background()
	_ = st.PutCloudProvider(ctx, store.CloudProvider{ID: "cp", Name: "h", Type: "hetzner", ConfigEnc: []byte("x"), CreatedAt: time.Now()})
	if err := st.PutFloatingIP(ctx, store.FloatingIP{ID: id, ProviderID: "cp", AddressID: id, IP: ip, Project: project, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

// A floating IP is one more address of the load balancers it is linked to.
func TestFloatingIPsBelongToTheirBalancers(t *testing.T) {
	ctx := context.Background()
	m, st, _ := setup(t)
	link(t, st, "f1", "192.0.2.10", "")
	link(t, st, "f2", "192.0.2.20", "shop")

	if got := m.Expected(ctx, "shop"); !slices.Equal(got, []string{"203.0.113.1", "192.0.2.10"}) {
		t.Errorf("shop on the default load balancer: %v", got)
	}
	if _, err := m.Set(ctx, "prj_1", []string{"lb1"}); err != nil {
		t.Fatal(err)
	}
	if got := m.Expected(ctx, "shop"); !slices.Equal(got, []string{"198.51.100.1", "192.0.2.20"}) {
		t.Errorf("shop on its own load balancer: %v", got)
	}
	if got := m.Extra(ctx, "shop"); !slices.Equal(got, []string{"192.0.2.20"}) {
		t.Errorf("shop's extra addresses: %v", got)
	}
}

// The holder has the floating IP on its interface; it stays known by its own.
func TestNodesKeepTheirOwnAddress(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.W.ExecContext(ctx, `INSERT INTO nodes (id, name, status, info, cert_serial, created_at, status_at)
		VALUES ('n1', 'lb1', 'ready', '{"addresses":["192.0.2.10","198.51.100.1"]}', '1', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	pool := store.IndexPool{Kind: "mesh", Min: 1, Max: 9}
	if _, err := st.AllocateNodeNetwork(ctx, "n1", pool, store.IndexPool{Kind: "subnet", Min: 1, Max: 9}, time.Hour, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetNodeWireGuard(ctx, "n1", "key", "10.0.0.5:51820", time.Now()); err != nil {
		t.Fatal(err)
	}
	link(t, st, "f1", "192.0.2.10", "")
	m := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := m.Load(ctx); err != nil {
		t.Fatal(err)
	}
	m.EdgeNodes = func() []string { return []string{"lb1"} }
	if got := m.Expected(ctx, ""); !slices.Equal(got, []string{"198.51.100.1", "192.0.2.10"}) {
		t.Errorf("addresses %v", got)
	}
	ips, err := m.NodeIPs(ctx)
	if err != nil || len(ips["lb1"]) != 2 || slices.Contains(ips["lb1"], "192.0.2.10") {
		t.Errorf("node addresses %v %v", ips, err)
	}
}

// A provider load balancer is the front door: a domain may point at it, and
// names that follow hold its addresses, not the servers behind it.
func TestProviderBalancerIsTheFrontDoor(t *testing.T) {
	ctx := context.Background()
	m, st, _ := setup(t)
	link(t, st, "f1", "192.0.2.10", "")
	if err := st.PutCloudBalancer(ctx, store.CloudBalancer{ID: "b1", ProviderID: "cp", BalancerID: "7", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// Until the provider has said what its addresses are, nothing changes.
	if got := m.Followed(ctx, "shop"); !slices.Equal(got, []string{"203.0.113.1", "192.0.2.10"}) {
		t.Errorf("before: %v", got)
	}
	if err := st.SetCloudBalancerSeen(ctx, store.CloudBalancer{ID: "b1", IPs: "192.0.2.50 2001:db8::50"}); err != nil {
		t.Fatal(err)
	}
	if got := m.Expected(ctx, "shop"); !slices.Equal(got, []string{"203.0.113.1", "192.0.2.10", "192.0.2.50", "2001:db8::50"}) {
		t.Errorf("expected: %v", got)
	}
	if got := m.Followed(ctx, "shop"); !slices.Equal(got, []string{"192.0.2.50", "2001:db8::50"}) {
		t.Errorf("followed: %v", got)
	}
	if got := m.Extra(ctx, "shop"); len(got) != 3 {
		t.Errorf("extra: %v", got)
	}
}
