package lbhealth

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"
)

var (
	ip1 = netip.MustParseAddr("203.0.113.1")
	ip2 = netip.MustParseAddr("203.0.113.2")
	ip3 = netip.MustParseAddr("203.0.113.3")
)

type fake struct {
	t         *testing.T
	m         *Manager
	now       time.Time
	targets   []Target
	witnesses []Witness
	down      map[string]bool // "witness/ip", or "ip" for every witness
	offline   bool
	asked     map[string]int
	mu        sync.Mutex // targets are tested side by side
}

func newFake(t *testing.T, targets []netip.Addr, witnesses ...string) *fake {
	f := &fake{t: t, now: time.Unix(1_700_000_000, 0), down: map[string]bool{}, asked: map[string]int{}}
	for i, ip := range targets {
		f.targets = append(f.targets, Target{IP: ip, NodeID: "lb" + string(rune('1'+i)), Zone: "eu-1"})
	}
	for _, w := range witnesses {
		f.witnesses = append(f.witnesses, Witness{ID: w, Zone: "us-1"})
	}
	f.m = &Manager{
		Targets:   func() []Target { return f.targets },
		Witnesses: func() []Witness { return f.witnesses },
		Offline:   func() bool { return f.offline },
		Probe: func(_ context.Context, witness string, t Target) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.asked[witness]++
			if f.down[t.IP.String()] || f.down[witness+"/"+t.IP.String()] {
				return errors.New("connection timed out")
			}
			return nil
		},
		Now: func() time.Time { return f.now },
	}
	return f
}

// rounds runs n rounds, 5 s apart.
func (f *fake) rounds(n int) {
	for range n {
		f.m.Round(context.Background())
		f.now = f.now.Add(Every)
	}
}

func (f *fake) healthy() (out []netip.Addr) {
	for _, s := range f.m.States() {
		if s.Healthy {
			out = append(out, s.IP)
		}
	}
	return out
}

func (f *fake) want(step string, ips ...netip.Addr) {
	f.t.Helper()
	if got := f.healthy(); !slices.Equal(got, ips) {
		f.t.Errorf("%s: healthy %v, want %v", step, got, ips)
	}
}

// One witness's trouble is not the load balancer's: two must fail, and when
// they disagree a third decides.
func TestTwoWitnessesNeeded(t *testing.T) {
	f := newFake(t, []netip.Addr{ip1, ip2}, "w1", "w2", "w3")
	f.down["w1/203.0.113.1"] = true
	f.rounds(10)
	f.want("one witness cannot reach it", ip1, ip2)
	if f.asked["w3"] == 0 {
		t.Error("the third witness was never asked")
	}
	f.down["203.0.113.1"] = true
	f.rounds(2)
	f.want("two rounds", ip1, ip2)
	f.rounds(1)
	f.want("three rounds", ip2)
	s := f.m.States()[0]
	if s.Error == "" || len(s.Seen) < 2 || s.Since.IsZero() {
		t.Errorf("state %+v", s)
	}
}

func TestFlappingStaysOut(t *testing.T) {
	f := newFake(t, []netip.Addr{ip1, ip2}, "w1", "w2")
	var changes int
	f.m.Subscribe(func([]State) { changes++ })
	f.down["203.0.113.1"] = true
	f.rounds(3)
	f.want("down", ip2)
	for range 5 { // 30 s up, one failure
		delete(f.down, "203.0.113.1")
		f.rounds(6)
		f.down["203.0.113.1"] = true
		f.rounds(1)
	}
	f.want("flapping", ip2)
	delete(f.down, "203.0.113.1")
	f.rounds(11)
	f.want("55 s clean", ip2)
	f.rounds(1)
	f.want("60 s clean", ip1, ip2)
	if changes != 3 { // first round, down, back
		t.Errorf("%d notifications", changes)
	}
}

// With most of them failing at once the trouble is likely in the measuring:
// the last decision stands for two minutes, and no decision ever leaves none.
func TestAllDownKeepsLast(t *testing.T) {
	f := newFake(t, []netip.Addr{ip1, ip2, ip3}, "w1", "w2")
	f.rounds(1)
	f.down["203.0.113.1"], f.down["203.0.113.2"] = true, true
	f.rounds(6)
	f.want("two of three at once", ip1, ip2, ip3)
	f.rounds(24)
	f.want("still failing after two minutes", ip3)

	f = newFake(t, []netip.Addr{ip1, ip2}, "w1", "w2")
	f.rounds(1)
	f.down["203.0.113.1"], f.down["203.0.113.2"] = true, true
	f.rounds(60)
	f.want("none is never the answer", ip1, ip2)
}

func TestOneWitnessDecides(t *testing.T) {
	f := newFake(t, []netip.Addr{ip1, ip2}, "w1")
	f.down["203.0.113.1"] = true
	f.rounds(3)
	f.want("one witness", ip2)
	// The target's own node is no witness for it.
	f = newFake(t, []netip.Addr{ip1}, "lb1")
	f.down["203.0.113.1"] = true
	f.rounds(5)
	f.want("nobody to ask", ip1)
}

func TestControllerOutageFreezes(t *testing.T) {
	f := newFake(t, []netip.Addr{ip1, ip2, ip3}, "w1", "w2")
	f.rounds(1)
	f.offline = true
	f.down["203.0.113.1"] = true
	f.rounds(20)
	f.want("controller offline", ip1, ip2, ip3)
	f.rounds(6)
	f.want("after two minutes", ip2, ip3)
}
