//go:build linux

package netcfg

import (
	"errors"
	"fmt"
	"net"
	"net/netip"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// applyExtra sets the floating IPs this node holds on its public interface.
func (m *Manager) applyExtra(want []string) error {
	return syncExtra(parseAddrs(want), extraOps{
		Present: func() ([]netip.Addr, error) {
			list, err := netlink.AddrList(nil, netlink.FAMILY_ALL)
			if err != nil {
				return nil, err
			}
			var out []netip.Addr
			for _, a := range list {
				if ip, ok := netip.AddrFromSlice(a.IP); ok {
					out = append(out, ip.Unmap())
				}
			}
			return out, nil
		},
		Add: func(a netip.Addr) error {
			link, err := publicLink(a.Is6())
			if err != nil {
				return err
			}
			if err := netlink.AddrAdd(link, hostAddr(a)); err != nil && !errors.Is(err, unix.EEXIST) {
				return fmt.Errorf("add %s to %s: %w", a, link.Attrs().Name, err)
			}
			m.log.Info("floating IP set", "address", a, "interface", link.Attrs().Name)
			return nil
		},
		Del: func(a netip.Addr) error {
			links, err := netlink.LinkList()
			if err != nil {
				return err
			}
			for _, link := range links {
				err := netlink.AddrDel(link, hostAddr(a))
				if err == nil {
					m.log.Info("floating IP removed", "address", a, "interface", link.Attrs().Name)
					return nil
				}
			}
			return fmt.Errorf("remove %s: no interface has it", a)
		},
		Load: func() []netip.Addr { return loadExtra(m.dataDir) },
		Save: func(l []netip.Addr) error { return saveExtra(m.dataDir, l) },
	})
}

func hostAddr(a netip.Addr) *netlink.Addr {
	return &netlink.Addr{IPNet: &net.IPNet{IP: a.AsSlice(), Mask: net.CIDRMask(a.BitLen(), a.BitLen())}}
}

// publicLink is the interface of the default route.
func publicLink(v6 bool) (netlink.Link, error) {
	family := netlink.FAMILY_V4
	if v6 {
		family = netlink.FAMILY_V6
	}
	routes, err := netlink.RouteList(nil, family)
	if err != nil {
		return nil, err
	}
	var best *netlink.Route
	for i, r := range routes {
		isDefault := r.Dst == nil
		if !isDefault {
			ones, _ := r.Dst.Mask.Size()
			isDefault = ones == 0
		}
		if isDefault && r.LinkIndex > 0 && (best == nil || r.Priority < best.Priority) {
			best = &routes[i]
		}
	}
	if best == nil {
		return nil, errors.New("no default route to find the public interface")
	}
	return netlink.LinkByIndex(best.LinkIndex)
}
