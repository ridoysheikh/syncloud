package sysinfo

import (
	"net/netip"
	"slices"
	"testing"
)

// Only addresses the internet can reach, and not the ones SynCloud or Docker
// made for themselves.
func TestPublicAddressesOnly(t *testing.T) {
	addr := func(s ...string) (out []netip.Addr) {
		for _, a := range s {
			out = append(out, netip.MustParseAddr(a))
		}
		return out
	}
	got := publicAddresses([]netIface{
		{Name: "lo", Addrs: addr("127.0.0.1", "::1")},
		{Name: "eth0", Addrs: addr("203.0.113.5", "10.0.0.5", "fe80::1", "2a01:4f8::5", "203.0.113.6")},
		{Name: "eth1", Addrs: addr("100.64.1.1", "192.168.1.2", "fd00::2", "169.254.3.4")},
		{Name: "docker0", Addrs: addr("198.51.100.1")},
		{Name: "br-4f2a", Addrs: addr("198.51.100.2")},
		{Name: "veth91ab", Addrs: addr("198.51.100.3")},
		{Name: "wg-syncloud", Addrs: addr("198.51.100.4")},
	})
	if want := []string{"203.0.113.5", "2a01:4f8::5", "203.0.113.6"}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}
