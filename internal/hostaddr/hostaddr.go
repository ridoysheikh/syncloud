// Package hostaddr finds the addresses this server is reached at from outside.
package hostaddr

import (
	"net"
	"net/netip"
	"slices"
	"strings"
)

// Addresses are this server's IPv4 addresses that a name server answers on:
// not loopback, not link-local, not those of containers or the private network.
func Addresses() []netip.Addr {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, i := range ifaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || Internal(i.Name) {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			p, err := netip.ParsePrefix(a.String())
			if err == nil && p.Addr().Is4() && !p.Addr().IsLinkLocalUnicast() {
				out = append(out, p.Addr())
			}
		}
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return out
}

// Internal reports an interface of Docker or of SynCloud's private network.
func Internal(name string) bool {
	for _, prefix := range []string{"docker", "br-", "veth", "syncloud", "wg-"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
