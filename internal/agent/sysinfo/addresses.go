package sysinfo

// The server's public addresses (Phase 30c).

import (
	"net"
	"net/netip"
	"slices"
	"strings"
)

type netIface struct {
	Name  string
	Addrs []netip.Addr
}

// Carrier-grade NAT, which also Tailscale and the like hand out.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// publicAddresses are the addresses the internet can reach, without those of
// interfaces Docker and SynCloud made.
func publicAddresses(ifaces []netIface) []string {
	var out []string
	for _, i := range ifaces {
		if i.Name == "lo" || strings.HasPrefix(i.Name, "docker") || strings.HasPrefix(i.Name, "br-") ||
			strings.HasPrefix(i.Name, "veth") || strings.HasPrefix(i.Name, "wg") || strings.HasPrefix(i.Name, "syncloud") {
			continue
		}
		for _, a := range i.Addrs {
			a = a.Unmap()
			if a.IsGlobalUnicast() && !a.IsPrivate() && !cgnat.Contains(a) && !slices.Contains(out, a.String()) {
				out = append(out, a.String())
			}
		}
	}
	return out
}

// PublicAddresses lists this server's.
func PublicAddresses() []string {
	list, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var ifaces []netIface
	for _, i := range list {
		if i.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		n := netIface{Name: i.Name}
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				n.Addrs = append(n.Addrs, p.Addr())
			}
		}
		ifaces = append(ifaces, n)
	}
	return publicAddresses(ifaces)
}
