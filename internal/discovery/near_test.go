package discovery

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/topology"
)

// Each node gets its own zone's directory; databases, DNS names and security
// groups are the same everywhere.
func TestDirectoryPerZone(t *testing.T) {
	d := &agentv1.Discovery{
		Generation: 7,
		Services: []*agentv1.VirtualService{
			{Id: "web", Vip: "10.92.0.1", Ports: []*agentv1.VirtualPort{{Protocol: "tcp", Port: 80, Backends: []string{"10.91.1.2:80", "10.91.2.2:80", "10.91.3.2:80"}}}},
			{Id: "db", Vip: "10.92.0.2", Ports: []*agentv1.VirtualPort{{Protocol: "tcp", Port: 5432, Backends: []string{"10.91.1.9:5432", "10.91.3.9:5432"}}}},
		},
		Records: []*agentv1.DNSRecord{{Name: "tasks.web.production.shop.syncloud.internal", Ips: []string{"10.91.1.2", "10.91.2.2", "10.91.3.2"}}},
	}
	x := directory{d: d, at: map[string]topology.Place{
		"10.91.1.2": {Region: "eu", Zone: "z1"},
		"10.91.2.2": {Region: "eu", Zone: "z2"},
		"10.91.3.2": {Region: "us", Zone: "z9"},
	}}
	for _, c := range []struct {
		from topology.Place
		want []string
	}{
		{topology.Place{Region: "eu", Zone: "z1"}, []string{"10.91.1.2:80"}},
		{topology.Place{Region: "eu", Zone: "z2"}, []string{"10.91.2.2:80"}},
		{topology.Place{Region: "ap", Zone: "z5"}, []string{"10.91.1.2:80", "10.91.2.2:80", "10.91.3.2:80"}},
		{topology.Place{}, []string{"10.91.1.2:80", "10.91.2.2:80", "10.91.3.2:80"}},
	} {
		got := x.near(c.from)
		if b := got.Services[0].Ports[0].Backends; !slices.Equal(b, c.want) {
			t.Errorf("%+v: %v, want %v", c.from, b, c.want)
		}
		all := got.Services[0].Ports[0].AllBackends
		if narrowed := len(c.want) < 3; narrowed && len(all) != 3 || !narrowed && all != nil {
			t.Errorf("%+v: the full list sent along: %v", c.from, all)
		}
		if b := got.Services[1].Ports[0].Backends; len(b) != 2 {
			t.Errorf("%+v: a database's members changed: %v", c.from, b)
		}
		if got.Generation != 7 || len(got.Records[0].Ips) != 3 {
			t.Errorf("%+v: %v", c.from, got)
		}
	}
	if len(d.Services[0].Ports[0].Backends) != 3 {
		t.Error("the full directory was changed")
	}
	if got := x.addrs(topology.Place{Region: "eu", Zone: "z2"}, []string{"http://10.91.1.2:80", "http://10.91.2.2:80"}); !slices.Equal(got, []string{"http://10.91.2.2:80"}) {
		t.Errorf("addresses: %v", got)
	}
	if got := x.addrs(topology.Place{Region: "eu"}, []string{"10.92.0.2:5432"}); len(got) != 1 {
		t.Errorf("an address that is no task: %v", got)
	}
}

// fakeDatabases is a database with a replica in each of two regions.
type fakeDatabases struct{}

func (fakeDatabases) Directory(context.Context, func(int) string, store.IndexPool, time.Duration) ([]*agentv1.VirtualService, []*agentv1.DNSRecord) {
	return []*agentv1.VirtualService{{Id: "dbrx", Vip: "10.92.0.9", Ports: []*agentv1.VirtualPort{{Protocol: "tcp", Port: 5432, Backends: []string{"10.91.1.9:5432", "10.91.3.9:5432"}}}}}, nil
}

func (fakeDatabases) MemberNodes(context.Context) map[string]string {
	return map[string]string{"10.91.1.9": "n1", "10.91.3.9": "n3"}
}

// A database's read address leads to the nearest replica.
func TestReadReplicaNearest(t *testing.T) {
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m := NewManager(st, nil, nil, slog.New(slog.DiscardHandler))
	m.Databases = fakeDatabases{}
	m.Places = func(node string) topology.Place {
		return map[string]topology.Place{"n1": {Region: "eu", Zone: "a"}, "n3": {Region: "us", Zone: "a"}}[node]
	}
	x, _, err := m.build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := x.near(topology.Place{Region: "us", Zone: "a"}).Services[0].Ports[0]
	if !slices.Equal(got.Backends, []string{"10.91.3.9:5432"}) || len(got.AllBackends) != 2 {
		t.Fatalf("from us: %v (all %v)", got.Backends, got.AllBackends)
	}
}
