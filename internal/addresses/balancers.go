package addresses

// Provider load balancers follow health too (Phase 30c): their server
// targets are the healthy nodes of the load balancers they were linked to.

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/cloud"
)

// ProviderBalancer is a provider's load balancer linked to a group, with
// what the provider last said about it.
type ProviderBalancer struct {
	ID, ProviderID, BalancerID string
	Project                    string // whose load balancers ("" = the default)
	Name                       string
	IPs                        []netip.Addr // what names point at
	Sources                    []netip.Addr // what may send the PROXY protocol
	ProxyProtocol, Forwards    bool
	Note                       string // why it cannot be trusted by itself
}

func (b ProviderBalancer) label() string {
	if b.Name != "" {
		return b.Name
	}
	return b.BalancerID
}

// BalancerLinks keeps the linked provider load balancers.
type BalancerLinks interface {
	Balancers(ctx context.Context) ([]ProviderBalancer, error)
	// Seen records what the provider says about one.
	Seen(ctx context.Context, b ProviderBalancer) error
}

// keepTargets makes one balancer's targets the healthy nodes of its group.
// Servers that are not the cluster's are somebody else's and stay.
func (m *Mover) keepTargets(ctx context.Context, b ProviderBalancer) error {
	m.mu.Lock()
	down := m.down
	m.mu.Unlock()
	group := m.Balancers(b.Project)
	var fit []Node
	var names []string
	for _, n := range group {
		if n.Ready && !(n.Main.IsValid() && down[n.Main]) {
			fit = append(fit, n)
			names = append(names, n.ID)
		}
	}
	slices.Sort(names)
	key := strings.Join(names, ",")
	m.mu.Lock()
	fresh := m.healthy[b.ID] == key && m.Now().Sub(m.looked[b.ID]) < lookEvery
	last := m.problems[b.ID]
	m.mu.Unlock()
	if fresh {
		if last != "" {
			return errors.New(last)
		}
		return nil
	}

	p, err := m.BalancerProvider(ctx, b.ProviderID)
	if err != nil {
		return err
	}
	list, err := p.Balancers(ctx)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(list, func(l cloud.LoadBalancer) bool { return l.ID == b.BalancerID })
	if at < 0 {
		return fmt.Errorf("the provider no longer has this load balancer")
	}
	lb := list[at]
	now := b
	now.Name, now.IPs, now.Sources, now.ProxyProtocol, now.Forwards, now.Note = lb.Name, lb.IPs, lb.Sources, lb.ProxyProtocol, lb.Forwards, lb.Untrusted
	trust := !slices.Equal(now.Sources, b.Sources) || now.ProxyProtocol != b.ProxyProtocol || now.Forwards != b.Forwards
	if trust || now.Name != b.Name || !slices.Equal(now.IPs, b.IPs) || now.Note != b.Note {
		if err := m.BalancerLinks.Seen(ctx, now); err != nil {
			return err
		}
		if trust && m.TrustChanged != nil {
			m.TrustChanged()
		}
	}

	servers, err := p.Servers(ctx)
	if err != nil {
		return err
	}
	ours := map[string]bool{}
	for _, n := range m.Nodes() {
		if s := serverOf(n, servers); s != nil {
			ours[s.ID] = true
		}
	}
	var healthy []string
	for _, n := range fit {
		if s := serverOf(n, servers); s != nil {
			ours[s.ID] = true
			healthy = append(healthy, s.ID)
		}
	}
	if len(healthy) == 0 {
		return errors.New("no healthy load balancer node is a server at this provider; its targets are left as they are")
	}
	var want []string
	for _, s := range lb.Servers {
		if !ours[s] || slices.Contains(healthy, s) {
			want = append(want, s)
		}
	}
	for _, s := range healthy {
		if !slices.Contains(want, s) {
			want = append(want, s)
		}
	}
	if !slices.Equal(slices.Sorted(slices.Values(want)), slices.Sorted(slices.Values(lb.Servers))) {
		if err := p.SyncTargets(ctx, b.BalancerID, want); err != nil {
			return err
		}
		if m.Log != nil {
			m.Log.Info("load balancer targets changed", "name", now.label(), "servers", want)
		}
	}
	m.mu.Lock()
	if m.healthy == nil {
		m.healthy = map[string]string{}
	}
	if m.looked == nil {
		m.looked, m.seen = map[string]time.Time{}, map[string]bool{}
	}
	m.healthy[b.ID], m.looked[b.ID] = key, m.Now()
	m.mu.Unlock()
	if now.Note != "" {
		return errors.New(now.Note)
	}
	return nil
}
