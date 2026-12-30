package netcfg

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	mdns "github.com/miekg/dns"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/geodns"
)

var testZones = &agentv1.DNSZones{Serve: true, Zones: []*agentv1.DNSZones_Zone{{
	Name:        "lb.example.com",
	NameServers: []*agentv1.DNSZones_NameServer{{Host: "ns1.example.com", Address: "192.0.2.1"}},
	Pools: []*agentv1.DNSZones_Pool{{Name: "shop", Targets: []*agentv1.DNSZones_Target{
		{Address: "192.0.2.10", Region: "eu"},
	}}},
}}}

func local(m *Manager) {
	m.geoPort = 0
	m.geoAddrs = func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("127.0.0.1")} }
}

func geoLookup(t *testing.T, addr string) int {
	t.Helper()
	q := new(mdns.Msg)
	q.SetQuestion("shop.lb.example.com.", mdns.TypeA)
	m, _, err := (&mdns.Client{Timeout: 2 * time.Second}).Exchange(q, addr)
	if err != nil {
		t.Fatalf("query %s: %v", addr, err)
	}
	return len(m.Answer)
}

// A name server goes on answering after a restart with the controller away.
func TestDNSZonesWorkFromTheSavedCopy(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ips := map[string]string{}
	d := fakeDocker(t, &ips)
	m := connectedManager(t, dir, d)
	local(m)
	m.SubmitDNSZones(testZones)
	addr := m.GeoDNSAddresses()
	if len(addr) != 1 || geoLookup(t, addr[0]) != 1 {
		t.Fatalf("not served: %v", addr)
	}
	m.saveTick(ctx)
	m.geo.Close()

	n, err := New(dir, d, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	local(n)
	n.serveDNSZones()
	defer n.geo.Close()
	if addr := n.GeoDNSAddresses(); len(addr) != 1 || geoLookup(t, addr[0]) != 1 {
		t.Fatalf("not served after a restart: %v", addr)
	}

	// No longer a name server: port 53 is given back.
	n.SubmitDNSZones(&agentv1.DNSZones{})
	if addr := n.GeoDNSAddresses(); len(addr) != 0 {
		t.Fatalf("still listening: %v", addr)
	}
}

// The location table arrives in pieces and is kept for the next start.
func TestGeoTableIsKept(t *testing.T) {
	dir := t.TempDir()
	ips := map[string]string{}
	d := fakeDocker(t, &ips)
	m := connectedManager(t, dir, d)
	var b geodns.Builder
	if err := b.Add(netip.MustParseAddr("203.0.113.0"), netip.MustParseAddr("203.0.113.255"), geodns.Location{Lat: 24, Lon: 90}); err != nil {
		t.Fatal(err)
	}
	raw := b.Table().Marshal()
	half := len(raw) / 2
	m.SubmitGeoTable(&agentv1.GeoTable{Version: "2026-12", Part: 0, Parts: 2, Data: raw[:half]})
	if m.GeoTableVersion() != "" {
		t.Fatal("half a table is not a table")
	}
	m.SubmitGeoTable(&agentv1.GeoTable{Version: "2026-12", Part: 1, Parts: 2, Data: raw[half:]})
	at, ok := m.locate(netip.MustParseAddr("203.0.113.7"))
	if m.GeoTableVersion() != "2026-12" || !ok || at.Lat != 24 {
		t.Fatalf("not installed: %q %v %v", m.GeoTableVersion(), at, ok)
	}

	// Pieces that don't belong together are dropped.
	m.SubmitGeoTable(&agentv1.GeoTable{Version: "2027-01", Part: 0, Parts: 2, Data: raw[:half]})
	m.SubmitGeoTable(&agentv1.GeoTable{Version: "2027-02", Part: 1, Parts: 2, Data: raw[half:]})
	if m.GeoTableVersion() != "2026-12" {
		t.Fatalf("mixed pieces installed: %q", m.GeoTableVersion())
	}

	n, err := New(dir, d, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	if at, ok := n.locate(netip.MustParseAddr("203.0.113.7")); !ok || at.Lat != 24 || n.GeoTableVersion() != "2026-12" {
		t.Fatalf("not there after a restart: %q %v %v", n.GeoTableVersion(), at, ok)
	}
}

// Each load balancer is tested once, however many names point at it, and this
// server tests itself locally: its public address may not lead back to it.
func TestGeoTargets(t *testing.T) {
	ips := map[string]string{}
	m := connectedManager(t, t.TempDir(), fakeDocker(t, &ips))
	local(m)
	pool := func(name string, addrs ...string) *agentv1.DNSZones_Pool {
		p := &agentv1.DNSZones_Pool{Name: name}
		for _, a := range addrs {
			p.Targets = append(p.Targets, &agentv1.DNSZones_Target{Address: a})
		}
		return p
	}
	m.SubmitDNSZones(&agentv1.DNSZones{SelfAddress: "192.0.2.10", Zones: []*agentv1.DNSZones_Zone{{
		Name: "lb.example.com", Pools: []*agentv1.DNSZones_Pool{pool("a", "192.0.2.10", "192.0.2.20"), pool("b", "192.0.2.20")},
	}}})
	// Not a name server: nothing to test.
	if got := m.geoTargets(); len(got) != 0 {
		t.Fatalf("targets without serving: %v", got)
	}
	m.zones.Serve = true
	if got := m.geoTargets(); len(got) != 2 {
		t.Fatalf("targets %v", got)
	}
	if got := m.probeAddress(netip.MustParseAddr("192.0.2.10")); got != "127.0.0.1" {
		t.Errorf("own address tested at %s", got)
	}
	if got := m.probeAddress(netip.MustParseAddr("192.0.2.20")); got != "192.0.2.20" {
		t.Errorf("other address tested at %s", got)
	}
}

func TestChallengeZonesReachTheController(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	up := &mdns.Server{PacketConn: pc, Handler: mdns.HandlerFunc(func(w mdns.ResponseWriter, q *mdns.Msg) {
		m := new(mdns.Msg)
		m.SetReply(q)
		m.Answer = []mdns.RR{&mdns.TXT{Hdr: mdns.RR_Header{Name: q.Question[0].Name, Rrtype: mdns.TypeTXT, Class: mdns.ClassINET}, Txt: []string{"t"}}}
		_ = w.WriteMsg(m)
	})}
	go func() { _ = up.ActivateAndServe() }()
	defer func() { _ = up.Shutdown() }()

	ips := map[string]string{}
	m := connectedManager(t, t.TempDir(), fakeDocker(t, &ips))
	local(m)
	z := proto.Clone(testZones).(*agentv1.DNSZones)
	z.ForwardZones, z.ForwardTo = []string{"acme.lb.example.com"}, pc.LocalAddr().String()
	m.SubmitDNSZones(z)
	defer m.geo.Close()
	q := new(mdns.Msg)
	q.SetQuestion("x.acme.lb.example.com.", mdns.TypeTXT)
	got, _, err := (&mdns.Client{Timeout: 2 * time.Second}).Exchange(q, m.GeoDNSAddresses()[0])
	if err != nil || len(got.Answer) != 1 {
		t.Fatalf("not forwarded: %v %v", got, err)
	}
}

// Measured times decide between regions, also after a restart without the
// controller.
func TestMeasuredTimesAreKept(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ips := map[string]string{}
	d := fakeDocker(t, &ips)
	m := connectedManager(t, dir, d)
	local(m)
	if m.geo.Rand == nil {
		t.Fatal("a name server never tries the second-best region")
	}
	m.geo.Rand = nil
	m.SubmitDNSZones(&agentv1.DNSZones{Serve: true, Zones: []*agentv1.DNSZones_Zone{{Name: "lb.example.com",
		Pools: []*agentv1.DNSZones_Pool{{Name: "shop", Targets: []*agentv1.DNSZones_Target{
			{Address: "192.0.2.10", Region: "eu"}, {Address: "198.51.100.10", Region: "asia"},
		}}}}}})
	addr := m.GeoDNSAddresses()
	if len(addr) != 1 || geoLookup(t, addr[0]) != 2 {
		t.Fatalf("not served: %v", addr)
	}
	m.SubmitMeasuredTimes(&agentv1.MeasuredTimes{Times: []*agentv1.MeasuredTime{
		{Area: "127.0.0.0/24", Region: "eu", Ms: 200}, {Area: "127.0.0.0/24", Region: "asia", Ms: 40}}})
	if n := geoLookup(t, addr[0]); n != 1 {
		t.Fatalf("measured times not used: %d addresses", n)
	}
	m.saveTick(ctx)
	m.geo.Close()

	n, err := New(dir, d, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	local(n)
	n.geo.Rand = nil
	n.serveDNSZones()
	defer n.geo.Close()
	if addr := n.GeoDNSAddresses(); len(addr) != 1 || geoLookup(t, addr[0]) != 1 {
		t.Fatalf("times lost in the restart: %v", addr)
	}
}

// A visitor nothing is known about gets the project's home region.
func TestUnknownVisitorGetsTheHomeRegion(t *testing.T) {
	ips := map[string]string{}
	m := connectedManager(t, t.TempDir(), fakeDocker(t, &ips))
	local(m)
	m.geo.Rand = nil
	defer m.geo.Close()
	m.SubmitDNSZones(&agentv1.DNSZones{Serve: true, Zones: []*agentv1.DNSZones_Zone{{Name: "lb.example.com",
		Pools: []*agentv1.DNSZones_Pool{{Name: "shop", Home: "asia", Targets: []*agentv1.DNSZones_Target{
			{Address: "192.0.2.10", Region: "eu"}, {Address: "198.51.100.10", Region: "asia"},
		}}}}}})
	addr := m.GeoDNSAddresses()
	if len(addr) != 1 || geoLookup(t, addr[0]) != 1 {
		t.Fatalf("want the home region alone: %v", addr)
	}
}
