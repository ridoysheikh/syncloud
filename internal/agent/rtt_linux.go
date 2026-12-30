package agent

import (
	"errors"
	"net/netip"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// socketRTTs are the established connections to a local port and their
// round-trip times, from the kernel's socket diagnostics.
func socketRTTs(port uint16) ([]rttConn, error) {
	const established = 1
	var out []rttConn
	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		list, err := netlink.SocketDiagTCPInfo(family)
		if err != nil && !errors.Is(err, netlink.ErrDumpInterrupted) {
			return nil, err
		}
		for _, s := range list {
			m := s.InetDiagMsg
			if m == nil || s.TCPInfo == nil || m.State != established || m.ID.SourcePort != port {
				continue
			}
			a, ok := netip.AddrFromSlice(m.ID.Destination)
			if !ok {
				continue
			}
			ms := min(max(s.TCPInfo.Rtt/1000, 1), rttMaxMillis)
			out = append(out, rttConn{netip.AddrPortFrom(a.Unmap(), m.ID.DestinationPort), ms})
		}
	}
	return out, nil
}
