package globaldns

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/geodns"
	"github.com/ridoysheikh/syncloud/internal/store"
)

var (
	ip1 = netip.MustParseAddr("192.0.2.1")
	ip2 = netip.MustParseAddr("198.51.100.1")
)

type fixture struct {
	m     *Manager
	sent  map[string][]*agentv1.ConnectResponse
	nodes []Node
	pools []Pool
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := &fixture{sent: map[string][]*agentv1.ConnectResponse{}, nodes: []Node{
		{ID: "n1", Name: "lb1", Region: "eu", Zone: "a", IP: ip1},
		{ID: "n2", Name: "lb2", Region: "asia", Zone: "a", IP: ip2},
		{ID: "n3", Name: "w1", Region: "eu", Zone: "b", IP: netip.MustParseAddr("192.0.2.3")},
		{ID: "n4", Name: "behind", Zone: "b"},
	}, pools: []Pool{{Name: "", IPs: []netip.Addr{ip1}}, {Name: "shop", Home: "asia", IPs: []netip.Addr{ip1, ip2}}}}
	f.m = New(st, slog.New(slog.DiscardHandler))
	f.m.Nodes = func(context.Context) []Node { return f.nodes }
	f.m.Pools = func(context.Context) []Pool { return f.pools }
	f.m.Send = func(node string, msg *agentv1.ConnectResponse) error {
		f.sent[node] = append(f.sent[node], msg)
		return nil
	}
	return f
}

func (f *fixture) connect(node string, features []string, geoVersion string) {
	f.m.Hooks().OnConnect(agentgw.Conn{Node: store.Node{ID: node}, Hello: &agentv1.Hello{Features: features, GeoVersion: geoVersion}})
}

// take is what a node was sent since the last take.
func (f *fixture) take(node string) []*agentv1.ConnectResponse {
	out := f.sent[node]
	delete(f.sent, node)
	return out
}

func zonesIn(msgs []*agentv1.ConnectResponse) (out []*agentv1.DNSZones) {
	for _, m := range msgs {
		if z := m.GetDnsZones(); z != nil {
			out = append(out, z)
		}
	}
	return out
}

func TestConfigureAndRecords(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	for name, c := range map[string]Config{
		"a domain itself":      {Zone: "example.com", NameServers: []string{"lb1"}},
		"not a name":           {Zone: "lb.exa mple.com", NameServers: []string{"lb1"}},
		"no name servers":      {Zone: "lb.example.com"},
		"unknown server":       {Zone: "lb.example.com", NameServers: []string{"nope"}},
		"server without an IP": {Zone: "lb.example.com", NameServers: []string{"behind"}},
		"the same twice":       {Zone: "lb.example.com", NameServers: []string{"lb1", "lb1"}},
	} {
		if err := f.m.Configure(ctx, c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := f.m.Configure(ctx, Config{Zone: "LB.Example.com.", NameServers: []string{"lb1", "lb2"}}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range f.m.Records(ctx) {
		got = append(got, r.Name+" "+r.Type+" "+r.Value)
	}
	want := []string{
		"lb-ns1.example.com A 192.0.2.1", "lb-ns2.example.com A 198.51.100.1",
		"lb.example.com NS lb-ns1.example.com", "lb.example.com NS lb-ns2.example.com",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("records:\n%s", strings.Join(got, "\n"))
	}
	if w := f.m.Warnings(ctx); len(w) != 0 {
		t.Errorf("two regions: %v", w)
	}
	if !f.m.IsNameServer("lb1") || f.m.IsNameServer("w1") {
		t.Error("name servers")
	}

	// It is still there after a restart.
	again := New(f.m.st, f.m.log)
	if err := again.Load(ctx); err != nil || again.Config().Zone != "lb.example.com" {
		t.Fatalf("reload: %v %+v", err, again.Config())
	}

	if err := f.m.Configure(ctx, Config{Zone: "lb.example.com", NameServers: []string{"lb1"}}); err != nil {
		t.Fatal(err)
	}
	if w := f.m.Warnings(ctx); len(w) != 1 {
		t.Errorf("one name server: %v", w)
	}
	f.nodes[1].Region = "eu"
	if err := f.m.Configure(ctx, Config{Zone: "lb.example.com", NameServers: []string{"lb1", "lb2"}}); err != nil {
		t.Fatal(err)
	}
	if w := f.m.Warnings(ctx); len(w) != 1 {
		t.Errorf("both in one zone: %v", w)
	}
}

func TestNameServersAreKeptSupplied(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	var b geodns.Builder
	if err := b.Add(netip.MustParseAddr("192.0.2.0"), netip.MustParseAddr("192.0.2.255"), geodns.Location{Lat: 50, Lon: 8}); err != nil {
		t.Fatal(err)
	}
	table := b.Table().Marshal()
	version := "2026-12"
	f.m.Table = func() ([]byte, string) { return table, version }
	f.m.Challenge = func() ([]string, string) { return []string{"acme.lb.example.com"}, "10.90.0.1:5353" }
	f.connect("n1", []string{"geodns"}, "")
	f.connect("n2", []string{"geodns"}, "2026-12")
	f.connect("n3", []string{"geodns"}, "")
	f.connect("n4", nil, "") // an older agent

	var applied Config
	f.m.Apply = func(c Config) { applied = c }
	if err := f.m.Configure(ctx, Config{Zone: "lb.example.com", NameServers: []string{"lb1", "lb2"}}); err != nil {
		t.Fatal(err)
	}
	f.m.Reconcile(ctx)
	if applied.Zone != "lb.example.com" {
		t.Fatalf("the controller's own part was not told: %+v", applied)
	}
	first := f.take("n1")
	z := zonesIn(first)
	if len(z) != 1 || !z[0].GetServe() || z[0].GetSelfAddress() != "192.0.2.1" || z[0].GetForwardTo() != "10.90.0.1:5353" {
		t.Fatalf("lb1: %v", z)
	}
	zone := z[0].GetZones()[0]
	if zone.GetName() != "lb.example.com" || len(zone.GetPools()) != 2 || zone.GetNameServers()[1].GetHost() != "lb-ns2.example.com" {
		t.Fatalf("zone: %v", zone)
	}
	if home := zone.GetPools()[1].GetHome(); home != "asia" {
		t.Fatalf("home region %q", home)
	}
	shop := zone.GetPools()[1].GetTargets()
	if shop[0].GetRegion() != "eu" || shop[0].GetLat() != 50 || shop[1].GetRegion() != "asia" || shop[1].GetLat() != 0 {
		t.Fatalf("targets: %v", shop)
	}
	var got []byte
	for _, m := range first {
		got = append(got, m.GetGeoTable().GetData()...)
	}
	if !slices.Equal(got, table) {
		t.Fatalf("lb1 got %d bytes of the table, want %d", len(got), len(table))
	}
	if m := f.take("n2"); len(zonesIn(m)) != 1 || len(m) != 1 {
		t.Fatalf("lb2 holds this table already: %d messages", len(m))
	}
	if z := zonesIn(f.take("n3")); len(z) != 1 || z[0].GetServe() || len(z[0].GetZones()) != 0 {
		t.Fatalf("w1 is told it serves nothing: %v", z)
	}
	if m := f.take("n4"); len(m) != 0 {
		t.Fatalf("an older agent is sent nothing: %v", m)
	}

	// Nothing changed: nothing is sent. A change goes to the name servers only.
	f.m.Reconcile(ctx)
	if len(f.sent) != 0 {
		t.Fatalf("sent again: %v", f.sent)
	}
	f.pools = f.pools[:1]
	f.m.Reconcile(ctx)
	if len(zonesIn(f.take("n1"))) != 1 || len(zonesIn(f.take("n2"))) != 1 || len(f.take("n3")) != 0 {
		t.Fatal("the change did not go to the name servers alone")
	}
	version = "2027-01"
	f.m.Reconcile(ctx)
	if len(f.take("n1")) == 0 || len(f.take("n2")) == 0 {
		t.Fatal("a new table was not sent")
	}

	// A node that connects again is told again.
	f.connect("n1", []string{"geodns"}, "2027-01")
	f.m.Reconcile(ctx)
	if m := f.take("n1"); len(m) != 1 || !zonesIn(m)[0].GetServe() {
		t.Fatalf("after reconnecting: %v", m)
	}

	// Turned off: they stop answering.
	if err := f.m.Configure(ctx, Config{}); err != nil {
		t.Fatal(err)
	}
	f.m.Reconcile(ctx)
	if z := zonesIn(f.take("n1")); len(z) != 1 || z[0].GetServe() {
		t.Fatalf("off: %v", z)
	}
}

func TestCheckAsksFromOutside(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	if err := f.m.Configure(ctx, Config{Zone: "lb.example.com", NameServers: []string{"lb1", "lb2"}}); err != nil {
		t.Fatal(err)
	}
	world := map[string][]string{
		"lb-ns1.example.com A": {"192.0.2.1"},
		"lb-ns2.example.com A": {"203.0.113.9"}, // wrong
		"lb.example.com NS":    {"lb-ns1.example.com.", "lb-ns2.example.com."},
		"lb.example.com A":     {"192.0.2.1"},
	}
	got := f.m.Check(ctx, func(_ context.Context, name, qtype string) []string { return world[name+" "+qtype] })
	ok := map[string]bool{}
	for _, c := range got {
		ok[c.Name] = c.OK
	}
	if len(got) != 4 || !ok["lb-ns1.example.com"] || ok["lb-ns2.example.com"] || !ok["Delegation"] || !ok["Answers"] {
		t.Fatalf("checks: %+v", got)
	}
}

// What the load balancers of two regions measured reaches the name servers.
func TestMeasuredTimesReachNameServers(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	f.m.Now = func() time.Time { return now }
	f.connect("n1", []string{"geodns"}, "")
	f.connect("n3", []string{"geodns"}, "")
	if err := f.m.Configure(ctx, Config{Zone: "lb.example.com", NameServers: []string{"lb1"}}); err != nil {
		t.Fatal(err)
	}
	report := func(node string, ms uint32) {
		f.m.Hooks().OnRttReport(store.Node{ID: node}, &agentv1.RttReport{Areas: []*agentv1.RttArea{{Area: "203.0.113.0/24", MedianMs: ms, Count: 25}}})
	}
	times := func(node string) (out []string, sent int) {
		for _, m := range f.take(node) {
			if mt := m.GetMeasuredTimes(); mt != nil {
				sent++
				for _, v := range mt.GetTimes() {
					out = append(out, fmt.Sprintf("%s %s %d", v.GetArea(), v.GetRegion(), v.GetMs()))
				}
			}
		}
		return out, sent
	}
	f.m.Reconcile(ctx)
	if _, n := times("n1"); n != 0 {
		t.Fatal("nothing measured, something sent")
	}
	report("n1", 30)
	report("n2", 180)
	report("unknown", 1)
	now = now.Add(6 * time.Minute)
	f.m.Reconcile(ctx)
	got, _ := times("n1")
	want := []string{"203.0.113.0/24 asia 180", "203.0.113.0/24 eu 30"}
	if !slices.Equal(got, want) {
		t.Fatalf("name server got %v", got)
	}
	if _, n := times("n3"); n != 0 {
		t.Error("a server that is no name server got them")
	}
	now = now.Add(time.Minute)
	f.m.Reconcile(ctx)
	if _, n := times("n1"); n != 0 {
		t.Error("sent again without a change")
	}
	// A name server that connects again is told at once.
	f.connect("n1", []string{"geodns"}, "")
	f.m.Reconcile(ctx)
	if got, _ := times("n1"); !slices.Equal(got, want) {
		t.Errorf("after reconnecting: %v", got)
	}
}

// A name server's name is in records at the registrar: deleting the one before
// it must not rename it.
func TestNameServersKeepTheirNames(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	if err := f.m.Configure(ctx, Config{Zone: "lb.example.com", NameServers: []string{"lb1", "lb2"}}); err != nil {
		t.Fatal(err)
	}
	f.nodes = f.nodes[1:] // lb1 is deleted
	var got []string
	for _, r := range f.m.Records(ctx) {
		got = append(got, r.Name+" "+r.Type+" "+r.Value)
	}
	want := []string{"lb-ns2.example.com A 198.51.100.1", "lb.example.com NS lb-ns2.example.com"}
	if !slices.Equal(got, want) {
		t.Errorf("records:\n%s", strings.Join(got, "\n"))
	}
	var hosts []string
	for _, ns := range f.m.zones(ctx, f.m.Config(), f.nodes).GetZones()[0].GetNameServers() {
		hosts = append(hosts, ns.GetHost()+" "+ns.GetAddress())
	}
	if !slices.Equal(hosts, []string{"lb-ns2.example.com 198.51.100.1"}) {
		t.Errorf("served: %v", hosts)
	}
}
