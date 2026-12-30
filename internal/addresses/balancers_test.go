package addresses

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/cloud"
	"github.com/ridoysheikh/syncloud/internal/lbhealth"
)

type fakeBalancerCloud struct {
	lb      cloud.LoadBalancer
	servers []cloud.CloudServer
	syncs   [][]string
	err     error
}

func (f *fakeBalancerCloud) Balancers(context.Context) ([]cloud.LoadBalancer, error) {
	return []cloud.LoadBalancer{f.lb}, f.err
}
func (f *fakeBalancerCloud) Servers(context.Context) ([]cloud.CloudServer, error) {
	return f.servers, f.err
}
func (f *fakeBalancerCloud) SyncTargets(_ context.Context, _ string, servers []string) error {
	if f.err != nil {
		return f.err
	}
	f.lb.Servers = slices.Clone(servers)
	f.syncs = append(f.syncs, servers)
	return nil
}

type fakeBalancerLinks struct {
	fakeLinks
	list []ProviderBalancer
}

func (f *fakeBalancerLinks) Balancers(context.Context) ([]ProviderBalancer, error) {
	return slices.Clone(f.list), nil
}

func (f *fakeBalancerLinks) Seen(_ context.Context, b ProviderBalancer) error {
	f.list[0] = b
	return nil
}

// A balancer of the group "" with lb1 (server 101) as its only target; the
// cluster also has lb2 (102) and a worker (103), and the provider a server
// that is not ours (999).
func balancerSetup() (*Mover, *fakeBalancerCloud, *fakeBalancerLinks, *int) {
	p := &fakeBalancerCloud{
		lb:      cloud.LoadBalancer{ID: "7", Name: "front", IPs: []netip.Addr{ip("192.0.2.50")}, Sources: []netip.Addr{ip("10.0.0.9")}, Servers: []string{"101", "103", "999"}, ProxyProtocol: true},
		servers: []cloud.CloudServer{{ID: "101", Name: "lb1"}, {ID: "102", Name: "lb2"}, {ID: "103", Name: "worker"}, {ID: "999", Name: "other"}},
	}
	links := &fakeBalancerLinks{list: []ProviderBalancer{{ID: "pb1", ProviderID: "p", BalancerID: "7"}}}
	group := []Node{
		{ID: "n1", Name: "lb1", Ready: true, Main: ip("203.0.113.1")},
		{ID: "n2", Name: "lb2", Ready: true, Main: ip("203.0.113.2")},
	}
	changed := 0
	m := &Mover{
		Links: &links.fakeLinks, BalancerLinks: links, Now: time.Now,
		BalancerProvider: func(context.Context, string) (cloud.BalancerProvider, error) { return p, nil },
		Balancers:        func(string) []Node { return group },
		Nodes:            func() []Node { return append(slices.Clone(group), Node{ID: "n3", Name: "worker", Ready: true}) },
		TrustChanged:     func() { changed++ },
	}
	return m, p, links, &changed
}

func unhealthy(ips ...string) (out []lbhealth.State) {
	for _, s := range ips {
		out = append(out, lbhealth.State{IP: ip(s), Healthy: false})
	}
	return out
}

// The targets are the healthy balancer nodes; what is not ours stays.
func TestBalancerTargetsFollowHealth(t *testing.T) {
	ctx := context.Background()
	m, p, links, changed := balancerSetup()
	m.Sync(ctx, nil)
	if !slices.Equal(p.lb.Servers, []string{"101", "999", "102"}) {
		t.Fatalf("targets: %v", p.lb.Servers)
	}
	b := links.list[0]
	if b.Name != "front" || !slices.Equal(b.IPs, []netip.Addr{ip("192.0.2.50")}) || !slices.Equal(b.Sources, []netip.Addr{ip("10.0.0.9")}) || !b.ProxyProtocol || *changed != 1 {
		t.Fatalf("remembered: %+v, %d changes", b, *changed)
	}
	m.Sync(ctx, unhealthy("203.0.113.1"))
	if !slices.Equal(p.lb.Servers, []string{"999", "102"}) {
		t.Fatalf("after lb1 went down: %v", p.lb.Servers)
	}
	if len(m.Problems()) != 0 || *changed != 1 {
		t.Fatalf("problems %v, %d changes", m.Problems(), *changed)
	}
}

// With no healthy node the list stays as it is: an empty one serves nobody.
func TestBalancerNeverLosesAllTargets(t *testing.T) {
	m, p, _, _ := balancerSetup()
	m.Sync(context.Background(), unhealthy("203.0.113.1", "203.0.113.2"))
	if len(p.syncs) != 0 {
		t.Fatalf("changed: %v", p.syncs)
	}
	got := m.Problems()
	if len(got) != 1 || got[0].Name != "front" {
		t.Fatalf("problems: %v", got)
	}
}

func TestBalancerProblemsAreShown(t *testing.T) {
	ctx := context.Background()
	m, p, links, _ := balancerSetup()
	p.err = errors.New("401 unauthorised")
	m.Sync(ctx, nil)
	if got := m.Problems(); len(got) != 1 || got[0].Error != "401 unauthorised" {
		t.Fatalf("problems: %v", got)
	}
	p.err = nil
	m.Sync(ctx, nil)
	if got := m.Problems(); len(got) != 0 {
		t.Fatalf("after it worked: %v", got)
	}
	later := time.Now().Add(2 * lookEvery)
	m.Now = func() time.Time { return later }
	p.lb.Untrusted = "trust the range"
	m.Sync(ctx, nil)
	if got := m.Problems(); len(got) != 1 || got[0].Error != "trust the range" || links.list[0].Note != "trust the range" {
		t.Fatalf("problems: %v", got)
	}
}
