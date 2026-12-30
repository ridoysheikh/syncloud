package addresses

import (
	"context"
	"net/netip"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// StoreLinks keeps the linked addresses in the store.
type StoreLinks struct{ Store *store.Store }

func (l StoreLinks) Floating(ctx context.Context) ([]Floating, error) {
	list, err := l.Store.ListFloatingIPs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Floating, 0, len(list))
	for _, f := range list {
		ip, err := netip.ParseAddr(f.IP)
		if err != nil {
			continue
		}
		out = append(out, Floating{ID: f.ID, ProviderID: f.ProviderID, AddressID: f.AddressID, IP: ip,
			Project: f.Project, Configure: f.Configure, Holder: f.Holder, MovedAt: f.MovedAt})
	}
	return out, nil
}

func (l StoreLinks) Held(ctx context.Context, id, node string, moved time.Time) error {
	return l.Store.SetFloatingHolder(ctx, id, node, moved)
}

func (l StoreLinks) Balancers(ctx context.Context) ([]ProviderBalancer, error) {
	list, err := l.Store.ListCloudBalancers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ProviderBalancer, 0, len(list))
	for _, b := range list {
		out = append(out, ProviderBalancer{ID: b.ID, ProviderID: b.ProviderID, BalancerID: b.BalancerID, Project: b.Project,
			Name: b.Name, IPs: parseIPs(b.IPs), Sources: parseIPs(b.Sources), ProxyProtocol: b.ProxyProtocol, Forwards: b.Forwards, Note: b.Note})
	}
	return out, nil
}

func (l StoreLinks) Seen(ctx context.Context, b ProviderBalancer) error {
	return l.Store.SetCloudBalancerSeen(ctx, store.CloudBalancer{ID: b.ID, Name: b.Name, IPs: joinIPs(b.IPs), Sources: joinIPs(b.Sources),
		ProxyProtocol: b.ProxyProtocol, Forwards: b.Forwards, Note: b.Note})
}

func parseIPs(s string) (out []netip.Addr) {
	for _, f := range strings.Fields(s) {
		if ip, err := netip.ParseAddr(f); err == nil {
			out = append(out, ip)
		}
	}
	return out
}

func joinIPs(list []netip.Addr) string {
	s := make([]string, len(list))
	for i, ip := range list {
		s[i] = ip.String()
	}
	return strings.Join(s, " ")
}
