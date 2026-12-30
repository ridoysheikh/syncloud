package agent

import (
	"net/netip"
	"testing"
)

// Only medians and counts per area leave the server, each connection counted
// once, and nothing from private addresses.
func TestRTTReportGroupsAreas(t *testing.T) {
	ap := netip.MustParseAddrPort
	w := newRTTWindow()
	w.add([]rttConn{
		{ap("203.0.113.5:1000"), 10}, {ap("[::ffff:203.0.113.6]:1000"), 30}, {ap("203.0.113.7:1"), 50},
		{ap("10.0.0.2:5"), 5}, {ap("127.0.0.1:5"), 1}, {ap("[fd00::1]:5"), 1},
		{ap("[2001:db8:1:2::3]:9"), 80},
	})
	// The same connection ten seconds later.
	w.add([]rttConn{{ap("203.0.113.5:1000"), 12}})

	got := w.take()
	if len(got) != 2 {
		t.Fatalf("areas: %v", got)
	}
	if a := got[0]; a.Area != "2001:db8:1::/48" || a.MedianMs != 80 || a.Count != 1 {
		t.Errorf("v6: %v", a)
	}
	if a := got[1]; a.Area != "203.0.113.0/24" || a.MedianMs != 30 || a.Count != 3 {
		t.Errorf("v4: %v", a)
	}
	if again := w.take(); len(again) != 0 {
		t.Errorf("sent twice: %v", again)
	}
}
