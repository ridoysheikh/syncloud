package agent

import (
	"net"
	"net/netip"
	"slices"
	"testing"
)

func TestSocketRTTsReadsTheKernel(t *testing.T) {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := uint16(l.Addr().(*net.TCPAddr).Port)
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	c, err := net.Dial("tcp", netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port).String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := <-accepted
	defer s.Close()

	got, err := socketRTTs(port)
	if err != nil {
		t.Skip("the kernel does not allow socket diagnostics here:", err)
	}
	client := netip.MustParseAddrPort(c.LocalAddr().String())
	if !slices.ContainsFunc(got, func(r rttConn) bool { return netip.AddrPortFrom(r.remote.Addr().Unmap(), r.remote.Port()) == client }) {
		t.Fatalf("the connection from %s is not there: %v", client, got)
	}
}
