package netcfg

// A node named as name server for a delegated subdomain answers for it.
// The zones are kept with the saved network, so it goes on
// answering after a reboot with the controller away.

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/agent/probe"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/geodns"
)

const dnsPort = 53

// Feature tells the controller this agent can be a name server.
const Feature = "geodns"

// SubmitDNSZones installs the delegated zones and starts or stops answering.
func (m *Manager) SubmitDNSZones(z *agentv1.DNSZones) {
	if !m.enabled {
		return
	}
	m.mu.Lock()
	m.zones = z
	m.mu.Unlock()
	m.serveDNSZones()
}

// GeoDNSAddresses is where the delegated zones are answered now.
func (m *Manager) GeoDNSAddresses() []string {
	m.geoMu.Lock()
	defer m.geoMu.Unlock()
	return slices.Clone(m.geoOn)
}

func (m *Manager) serveDNSZones() {
	m.mu.Lock()
	z := m.zones
	m.mu.Unlock()
	m.geoMu.Lock()
	defer m.geoMu.Unlock()
	m.geo.Update(zonesFrom(z))
	m.geo.Forward(z.GetForwardZones(), z.GetForwardTo())
	if !z.GetServe() {
		m.geo.Close()
		m.geoOn, m.geoFor = nil, nil
		return
	}
	addrs := m.geoAddrs()
	// Listening everywhere already; an address that was held is tried again.
	if len(m.geoOn) == len(addrs) && slices.Equal(addrs, m.geoFor) {
		return
	}
	on, err := m.geo.Listen(addrs, m.geoPort)
	if err != nil {
		m.log.Warn("name server for the delegated subdomain", "err", err)
	}
	m.geoOn, m.geoFor = on, addrs
}

func zonesFrom(z *agentv1.DNSZones) []geodns.Zone {
	var out []geodns.Zone
	for _, zone := range z.GetZones() {
		next := geodns.Zone{Name: strings.ToLower(strings.TrimSuffix(zone.GetName(), "."))}
		for _, ns := range zone.GetNameServers() {
			addr, _ := netip.ParseAddr(ns.GetAddress())
			next.NameServers = append(next.NameServers, geodns.NameServer{Host: ns.GetHost(), Addr: addr})
		}
		for _, p := range zone.GetPools() {
			pool := geodns.Pool{Name: p.GetName(), Home: p.GetHome()}
			for _, t := range p.GetTargets() {
				if addr, err := netip.ParseAddr(t.GetAddress()); err == nil {
					pool.Targets = append(pool.Targets, geodns.Target{IP: addr, Region: t.GetRegion(), Lat: t.GetLat(), Lon: t.GetLon()})
				}
			}
			next.Pools = append(next.Pools, pool)
		}
		out = append(out, next)
	}
	return out
}

// geoTargets is every load balancer a name of this node's zones points at.
func (m *Manager) geoTargets() []netip.Addr {
	m.mu.Lock()
	z := m.zones
	m.mu.Unlock()
	if !z.GetServe() {
		return nil
	}
	var out []netip.Addr
	for _, zone := range zonesFrom(z) {
		for _, p := range zone.Pools {
			for _, t := range p.Targets {
				out = append(out, t.IP)
			}
		}
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return slices.Compact(out)
}

// probeAddress is where a load balancer is tested: this server's own is
// tested locally, since behind NAT its public address may not lead back.
func (m *Manager) probeAddress(ip netip.Addr) string {
	m.mu.Lock()
	self := m.zones.GetSelfAddress()
	m.mu.Unlock()
	if ip.String() == self {
		return "127.0.0.1"
	}
	return ip.String()
}

func (m *Manager) probeLoadBalancer(ctx context.Context, ip netip.Addr) error {
	reply := probe.Do(ctx, &agentv1.ProbeRequest{Address: m.probeAddress(ip), Port: 443})
	if reply.GetError() != "" {
		return errors.New(reply.GetError())
	}
	return nil
}
