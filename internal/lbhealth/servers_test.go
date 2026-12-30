package lbhealth

import (
	"net/netip"
	"testing"
)

// A server holding a floating IP has two addresses: its death is still one
// server's, and must not be taken for the measuring being wrong.
func TestOneDeadServerWithTwoAddressesIsNotDoubted(t *testing.T) {
	f := newFake(t, []netip.Addr{ip1, ip2}, "w1", "w2", "w3")
	f.targets = append(f.targets, Target{IP: ip3, NodeID: f.targets[0].NodeID, Zone: f.targets[0].Zone})
	f.rounds(3)
	f.down[ip1.String()], f.down[ip3.String()] = true, true // one server of two dies
	f.rounds(4)
	down := 0
	for _, s := range f.m.States() {
		if !s.Healthy {
			down++
		}
	}
	if down != 2 {
		t.Fatalf("%d addresses marked down within 20 s of the server dying: %+v", down, f.m.States())
	}
}
