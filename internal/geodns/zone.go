// Package geodns answers DNS for a subdomain handed to the cluster's load
// balancers (Phase 30e): each visitor gets the nearest load balancers that
// answer, and it goes on working without the controller.
//
// It is authoritative for its zones only and never resolves anything else.
package geodns

import (
	"net/netip"
	"strings"
)

// Zone is one delegated subdomain.
type Zone struct {
	Name        string // lb.example.com
	NameServers []NameServer
	Pools       []Pool
}

// NameServer is a server the subdomain is delegated to.
type NameServer struct {
	Host string
	Addr netip.Addr
}

// Pool is the load balancers behind one name: <pool>.<zone>.
type Pool struct {
	Name    string
	Home    string // the project's home region ("": none)
	Targets []Target
}

// Target is one load balancer.
type Target struct {
	IP       netip.Addr
	Region   string
	Lat, Lon float64
}

func canonical(name string) string { return strings.ToLower(strings.TrimSuffix(name, ".")) }

// zoneOf is the zone a name belongs to, the longest first.
func zoneOf(zones []Zone, name string) (Zone, bool) {
	var found Zone
	ok := false
	for _, z := range zones {
		if (name == z.Name || strings.HasSuffix(name, "."+z.Name)) && len(z.Name) > len(found.Name) {
			found, ok = z, true
		}
	}
	return found, ok
}

func (z Zone) pool(name string) (Pool, bool) {
	for _, p := range z.Pools {
		if name == p.fqdn(z.Name) {
			return p, true
		}
	}
	return Pool{}, false
}

// fqdn is the pool's name; the one with no name of its own is the zone's.
func (p Pool) fqdn(zone string) string {
	if p.Name == "" {
		return zone
	}
	return p.Name + "." + zone
}

// hosts are the addresses of a name server named under its own zone.
func (z Zone) hosts(name string) (out []netip.Addr, ok bool) {
	for _, ns := range z.NameServers {
		if canonical(ns.Host) == name {
			out, ok = append(out, ns.Addr), true
		}
	}
	return out, ok
}

// within reports whether name has names below it, so it exists with no
// records of its own.
func (z Zone) within(name string) bool {
	suffix := "." + name
	for _, p := range z.Pools {
		if strings.HasSuffix(p.fqdn(z.Name), suffix) {
			return true
		}
	}
	for _, ns := range z.NameServers {
		if strings.HasSuffix(canonical(ns.Host), suffix) {
			return true
		}
	}
	return false
}

// pick is the addresses of one family to answer with: of the healthy load
// balancers, and of all of them when none looks healthy (a wrong test must
// not take a site offline), those of the region that suits the visitor.
func pick(p Pool, ipv6 bool, visitor Location, known bool, healthy func(netip.Addr) bool, ms map[string]uint32, explore bool) []netip.Addr {
	anyUp := false
	for _, t := range p.Targets {
		anyUp = anyUp || healthy == nil || healthy(t.IP)
	}
	var usable []Target
	for _, t := range p.Targets {
		if t.IP.Is6() == ipv6 && (!anyUp || healthy == nil || healthy(t.IP)) {
			usable = append(usable, t)
		}
	}
	var out []netip.Addr
	for _, t := range choose(usable, visitor, known, p.Home, ms, explore) {
		out = append(out, t.IP)
	}
	return out
}
