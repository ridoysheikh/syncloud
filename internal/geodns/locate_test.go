package geodns

import (
	"net"
	"net/netip"
	"slices"
	"testing"

	mdns "github.com/miekg/dns"
)

var places = map[string]Location{
	"dhaka":     {23.8, 90.4},
	"singapore": {1.35, 103.8},
	"frankfurt": {50.1, 8.7},
	"virginia":  {39.0, -77.5},
	"saopaulo":  {-23.5, -46.6},
}

func target(ip, region, place string) Target {
	p := places[place]
	return Target{IP: netip.MustParseAddr(ip), Region: region, Lat: p.Lat, Lon: p.Lon}
}

// visitors are the documentation networks used as clients.
var visitors = map[string]string{"203.0.113.0/24": "dhaka", "198.51.100.0/24": "saopaulo"}

func located(t *testing.T, targets []Target, home string) *Server {
	t.Helper()
	s := New()
	s.Update([]Zone{{Name: "lb.example.com", Pools: []Pool{{Name: "shop", Home: home, Targets: targets}}}})
	s.Locate = func(a netip.Addr) (Location, bool) {
		for net, place := range visitors {
			if netip.MustParsePrefix(net).Contains(a) {
				return places[place], true
			}
		}
		return Location{}, false
	}
	return s
}

func answer(t *testing.T, s *Server, from string, edit ...func(*mdns.Msg)) []string {
	t.Helper()
	got := addresses(ask(t, s, udp(from), "shop.lb.example.com", mdns.TypeA, edit...))
	slices.Sort(got)
	return got
}

func TestNearestByDistance(t *testing.T) {
	s := located(t, []Target{
		target("192.0.2.1", "eu", "frankfurt"),
		target("192.0.2.2", "asia", "singapore"),
		target("192.0.2.3", "asia", "singapore"),
	}, "eu")
	if got := answer(t, s, "203.0.113.5"); !slices.Equal(got, []string{"192.0.2.2", "192.0.2.3"}) {
		t.Fatalf("Dhaka: %v", got)
	}
	s = located(t, []Target{target("192.0.2.1", "eu", "frankfurt"), target("192.0.2.4", "us-east", "virginia")}, "eu")
	if got := answer(t, s, "198.51.100.5"); !slices.Equal(got, []string{"192.0.2.4"}) {
		t.Fatalf("São Paulo: %v", got)
	}
	// The nearest region being down, the next one answers.
	s.Healthy = func(ip netip.Addr) bool { return ip != netip.MustParseAddr("192.0.2.4") }
	if got := answer(t, s, "198.51.100.5"); !slices.Equal(got, []string{"192.0.2.1"}) {
		t.Fatalf("nearest down: %v", got)
	}
}

func TestUnknownAddressGetsTheHomeRegion(t *testing.T) {
	targets := []Target{target("192.0.2.1", "eu", "frankfurt"), target("192.0.2.2", "asia", "singapore")}
	if got := answer(t, located(t, targets, "asia"), "192.0.2.200"); !slices.Equal(got, []string{"192.0.2.2"}) {
		t.Fatalf("home asia: %v", got)
	}
	// No home region, or a home region that is down: everybody.
	if got := answer(t, located(t, targets, ""), "192.0.2.200"); len(got) != 2 {
		t.Fatalf("no home: %v", got)
	}
	s := located(t, targets, "asia")
	s.Healthy = func(ip netip.Addr) bool { return ip != netip.MustParseAddr("192.0.2.2") }
	if got := answer(t, s, "192.0.2.200"); !slices.Equal(got, []string{"192.0.2.1"}) {
		t.Fatalf("home down: %v", got)
	}
}

func TestResolverIsUsedWithoutSubnet(t *testing.T) {
	s := located(t, []Target{target("192.0.2.1", "eu", "frankfurt"), target("192.0.2.2", "asia", "singapore")}, "eu")
	// 1.1.1.1 sends no subnet: the resolver's own place counts.
	if got := answer(t, s, "203.0.113.5"); !slices.Equal(got, []string{"192.0.2.2"}) {
		t.Fatalf("resolver in Dhaka: %v", got)
	}
	// A subnet beats the resolver's place.
	subnet := func(q *mdns.Msg) {
		q.SetEdns0(1232, false)
		q.IsEdns0().Option = []mdns.EDNS0{&mdns.EDNS0_SUBNET{Code: mdns.EDNS0SUBNET, Family: 1, SourceNetmask: 24, Address: net.ParseIP("203.0.113.0").To4()}}
	}
	if got := answer(t, s, "198.51.100.5", subnet); !slices.Equal(got, []string{"192.0.2.2"}) {
		t.Fatalf("visitor in Dhaka behind a resolver in São Paulo: %v", got)
	}
}
