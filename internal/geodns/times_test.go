package geodns

import (
	"net/netip"
	"slices"
	"testing"
	"time"

	mdns "github.com/miekg/dns"
)

// timed is a name server with a European visitor and load balancers in
// Europe and Asia.
func timed(roll float64) *Server {
	s := New()
	s.Update([]Zone{{Name: "lb.example.com", Pools: []Pool{{Name: "shop", Targets: []Target{
		{IP: netip.MustParseAddr("192.0.2.10"), Region: "eu", Lat: 50, Lon: 8},
		{IP: netip.MustParseAddr("198.51.100.10"), Region: "asia", Lat: 1.3, Lon: 103.8},
	}}}}})
	s.Locate = func(netip.Addr) (Location, bool) { return Location{Lat: 48, Lon: 2}, true }
	s.Rand = func() float64 { return roll }
	return s
}

func shopFor(t *testing.T, s *Server) []string {
	t.Helper()
	return addresses(ask(t, s, udp("203.0.113.5"), "shop.lb.example.com", mdns.TypeA))
}

var visitorArea = Area(netip.MustParseAddr("203.0.113.5"))

func measured(eu, asia uint32) *Times {
	return NewTimes([]Measured{{Area: visitorArea, Region: "eu", Ms: eu}, {Area: visitorArea, Region: "asia", Ms: asia}})
}

func TestArea(t *testing.T) {
	for in, want := range map[string]string{"203.0.113.77": "203.0.113.0/24", "::ffff:203.0.113.77": "203.0.113.0/24",
		"2001:db8:12:34::9": "2001:db8:12::/48"} {
		if got := Area(netip.MustParseAddr(in)).String(); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestMeasuredBeatsDistance(t *testing.T) {
	s := timed(1)
	if got := shopFor(t, s); !slices.Equal(got, []string{"192.0.2.10"}) {
		t.Fatalf("by distance: %v", got)
	}
	s.UpdateTimes(measured(220, 40))
	if got := shopFor(t, s); !slices.Equal(got, []string{"198.51.100.10"}) {
		t.Fatalf("measured: %v", got)
	}
}

func TestTooFewSamplesUseDistance(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	r := NewRecorder()
	r.Now = func() time.Time { return now }
	r.Add("eu", visitorArea, 200, 20)
	r.Add("asia", visitorArea, 40, 19)
	if m := r.Measured(); len(m) != 0 {
		t.Fatalf("19 samples count: %v", m)
	}
	s := timed(1)
	s.UpdateTimes(NewTimes(r.Measured()))
	if got := shopFor(t, s); !slices.Equal(got, []string{"192.0.2.10"}) {
		t.Fatalf("too few: %v", got)
	}

	now = now.Add(2 * time.Hour)
	r.Add("asia", visitorArea, 40, 1)
	s.UpdateTimes(NewTimes(r.Measured()))
	if got := shopFor(t, s); !slices.Equal(got, []string{"198.51.100.10"}) {
		t.Fatalf("20 in each region: %v", got)
	}

	// A day later the samples no longer count.
	now = now.Add(24 * time.Hour)
	if m := r.Measured(); len(m) != 0 {
		t.Fatalf("yesterday's samples count: %v", m)
	}
}

func TestTwoPercentExplore(t *testing.T) {
	if got := shopFor(t, timed(0.019)); !slices.Equal(got, []string{"198.51.100.10"}) {
		t.Fatalf("explores: %v", got)
	}
	if got := shopFor(t, timed(0.02)); !slices.Equal(got, []string{"192.0.2.10"}) {
		t.Fatalf("the nearest: %v", got)
	}
	// An area without measurements explores too: that is how it gets them.
	s := timed(0)
	s.UpdateTimes(measured(220, 40))
	if got := shopFor(t, s); !slices.Equal(got, []string{"192.0.2.10"}) {
		t.Fatalf("second best measured: %v", got)
	}
}

func TestSlowerByUnderThirtyMsGivesBoth(t *testing.T) {
	s := timed(1)
	s.UpdateTimes(measured(65, 40))
	if got := shopFor(t, s); !slices.Equal(got, []string{"198.51.100.10", "192.0.2.10"}) {
		t.Fatalf("25 ms slower: %v", got)
	}
	s.UpdateTimes(measured(70, 40))
	if got := shopFor(t, s); !slices.Equal(got, []string{"198.51.100.10"}) {
		t.Fatalf("30 ms slower: %v", got)
	}
	// A region that does not answer is in neither.
	s.UpdateTimes(measured(45, 40))
	s.Healthy = func(a netip.Addr) bool { return a.String() == "192.0.2.10" }
	if got := shopFor(t, s); !slices.Equal(got, []string{"192.0.2.10"}) {
		t.Fatalf("asia down: %v", got)
	}
}

// The times sent to name servers stay small: the busiest areas first.
func TestMeasuredIsBounded(t *testing.T) {
	r := NewRecorder()
	for i := range maxMeasured {
		area := netip.PrefixFrom(netip.AddrFrom4([4]byte{20, byte(i >> 8), byte(i), 0}), 24)
		r.Add("eu", area, 10, 20)
		r.Add("asia", area, 90, 20)
	}
	busy := netip.MustParsePrefix("203.0.113.0/24")
	r.Add("eu", busy, 10, 500)
	r.Add("asia", busy, 90, 500)
	m := r.Measured()
	if len(m) > maxMeasured || !slices.ContainsFunc(m, func(v Measured) bool { return v.Area == busy }) {
		t.Fatalf("%d entries, busy area kept: %v", len(m), slices.ContainsFunc(m, func(v Measured) bool { return v.Area == busy }))
	}
}
