package main

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"slices"

	"github.com/ridoysheikh/syncloud/internal/acmedns"
	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/globaldns"
	"github.com/ridoysheikh/syncloud/internal/ingress"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// challengePort is where the name servers of a delegated subdomain reach the
// challenge server, over the private network. Not 5353: mDNS holds that on
// many hosts.
const challengePort = "5533"

// challengeZone is where new certificate challenges live under a delegated
// subdomain: it moves with the name servers, not with the controller's address.
func challengeZone(zone string) string { return "acme." + zone }

func newGlobalDNS(st *store.Store, log *slog.Logger, gw *agentgw.Gateway, registry *nodes.Registry, ingressMgr *ingress.Manager, acme *acmedns.Server, leaderNode string, leaderAddr netip.Addr) *globaldns.Manager {
	m := globaldns.New(st, log)
	m.Send = gw.Send
	m.Nodes = func(ctx context.Context) (out []globaldns.Node) {
		balancers := map[string]bool{leaderNode: true}
		for _, n := range ingressMgr.EdgeNodes() {
			balancers[n] = true
		}
		for n := range ingressMgr.Assigned() {
			balancers[n] = true
		}
		for _, v := range registry.List() {
			addr := ingressMgr.Addr(v.Name)
			if addr == "" && v.Name == leaderNode && ingressMgr.ControllerAddr != nil {
				addr = ingressMgr.ControllerAddr(ctx)
			}
			ip, _ := netip.ParseAddr(addr)
			out = append(out, globaldns.Node{ID: v.ID, Name: v.Name, Region: v.Region, Zone: v.Zone, IP: ip, LoadBalancer: balancers[v.Name]})
		}
		return out
	}
	// The subdomain itself is the default load balancers'; each project has
	// a name of its own under it.
	m.Pools = func(ctx context.Context) []globaldns.Pool {
		pool := func(name, project string) globaldns.Pool {
			p := globaldns.Pool{Name: name}
			for _, a := range ingressMgr.Expected(ctx, project) {
				if ip, err := netip.ParseAddr(a); err == nil {
					p.IPs = append(p.IPs, ip)
				}
			}
			return p
		}
		out := []globaldns.Pool{pool("", "")}
		projects, err := st.ListProjects(ctx)
		if err != nil {
			log.Warn("global DNS: list projects", "err", err)
		}
		for _, p := range projects {
			next := pool(p.Name, p.Name)
			next.Home = p.HomeRegion
			out = append(out, next)
		}
		return out
	}
	m.Challenge = func() ([]string, string) {
		zones := []string{challengeZone(m.Config().Zone)}
		if acme != nil && m.IsNameServer(leaderNode) {
			if old := acme.Config().Zone; old != "" {
				zones = append(zones, old)
			}
		}
		return zones, net.JoinHostPort(leaderAddr.String(), challengePort)
	}
	return m
}

// delegateChallenges keeps the challenge server in step with the subdomain.
// Where the leader's own server is a name server, its agent owns port 53: the
// challenge server answers privately, and the sslip.io zone reaches it the
// same way.
func delegateChallenges(acme *acmedns.Server, leaderNode string, leaderAddr netip.Addr, isNameServer func(string) bool, firewall func()) func(globaldns.Config) {
	var last globaldns.Config
	return func(c globaldns.Config) {
		var d acmedns.Delegation
		if c.Zone != "" {
			d = acmedns.Delegation{Zone: challengeZone(c.Zone), NS: globaldns.Host(c.Zone, 0),
				Private: net.JoinHostPort(leaderAddr.String(), challengePort), Yield: isNameServer(leaderNode)}
		}
		acme.Delegate(d)
		if last.Zone != c.Zone || !slices.Equal(last.NameServers, c.NameServers) {
			firewall()
		}
		last = c
	}
}
