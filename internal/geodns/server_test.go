package geodns

import (
	"net"
	"net/netip"
	"testing"
	"time"

	mdns "github.com/miekg/dns"
)

// reply records what the server answered.
type reply struct {
	from net.Addr
	msg  *mdns.Msg
}

func (r *reply) LocalAddr() net.Addr         { return &net.UDPAddr{} }
func (r *reply) RemoteAddr() net.Addr        { return r.from }
func (r *reply) WriteMsg(m *mdns.Msg) error  { r.msg = m; return nil }
func (r *reply) Write(b []byte) (int, error) { return len(b), nil }
func (r *reply) Close() error                { return nil }
func (r *reply) TsigStatus() error           { return nil }
func (r *reply) TsigTimersOnly(bool)         {}
func (r *reply) Hijack()                     {}

var zones = []Zone{{
	Name:        "lb.example.com",
	NameServers: []NameServer{{Host: "ns1.example.com", Addr: netip.MustParseAddr("192.0.2.1")}, {Host: "ns2.lb.example.com", Addr: netip.MustParseAddr("198.51.100.1")}},
	Pools: []Pool{{Name: "shop", Targets: []Target{
		{IP: netip.MustParseAddr("192.0.2.10"), Region: "eu"},
		{IP: netip.MustParseAddr("198.51.100.10"), Region: "asia"},
	}}},
}}

func udp(ip string) net.Addr { return &net.UDPAddr{IP: net.ParseIP(ip), Port: 4000} }

func ask(t *testing.T, s *Server, from net.Addr, name string, qtype uint16, edit ...func(*mdns.Msg)) *mdns.Msg {
	t.Helper()
	q := new(mdns.Msg)
	q.SetQuestion(mdns.Fqdn(name), qtype)
	for _, e := range edit {
		e(q)
	}
	w := &reply{from: from}
	s.ServeDNS(w, q)
	if w.msg == nil {
		t.Fatalf("no reply for %s", name)
	}
	return w.msg
}

func addresses(m *mdns.Msg) (out []string) {
	for _, rr := range m.Answer {
		switch a := rr.(type) {
		case *mdns.A:
			out = append(out, a.A.String())
		case *mdns.AAAA:
			out = append(out, a.AAAA.String())
		}
	}
	return out
}

func server() *Server {
	s := New()
	s.Update(zones)
	return s
}

func TestAnswersItsZone(t *testing.T) {
	s := server()
	m := ask(t, s, udp("203.0.113.5"), "Shop.LB.example.com", mdns.TypeA)
	if m.Rcode != mdns.RcodeSuccess || !m.Authoritative || len(addresses(m)) != 2 {
		t.Fatalf("A answer: %v", m)
	}
	if h := m.Answer[0].Header(); h.Ttl != 30 || h.Name != "Shop.LB.example.com." {
		t.Fatalf("header: ttl %d name %q", h.Ttl, h.Name)
	}
	if m := ask(t, s, udp("203.0.113.5"), "lb.example.com", mdns.TypeNS); len(m.Answer) != 2 {
		t.Fatalf("NS answer: %v", m)
	}
	if m := ask(t, s, udp("203.0.113.5"), "lb.example.com", mdns.TypeSOA); len(m.Answer) != 1 {
		t.Fatalf("SOA answer: %v", m)
	}
	// A name server named under the zone needs its address.
	if got := addresses(ask(t, s, udp("203.0.113.5"), "ns2.lb.example.com", mdns.TypeA)); len(got) != 1 || got[0] != "198.51.100.1" {
		t.Fatalf("name server address: %v", got)
	}
	m = ask(t, s, udp("203.0.113.5"), "nothing.lb.example.com", mdns.TypeA)
	if m.Rcode != mdns.RcodeNameError || len(m.Ns) != 1 {
		t.Fatalf("unknown name: %v", m)
	}
	if m := ask(t, s, udp("203.0.113.5"), "shop.lb.example.com", mdns.TypeTXT); m.Rcode != mdns.RcodeSuccess || len(m.Answer) != 0 || len(m.Ns) != 1 {
		t.Fatalf("TXT on a pool: %v", m)
	}
}

func TestRefusesOtherZones(t *testing.T) {
	s := server()
	for _, name := range []string{"example.com", "google.com", "xlb.example.com"} {
		m := ask(t, s, udp("203.0.113.5"), name, mdns.TypeA)
		if m.Rcode != mdns.RcodeRefused || len(m.Answer) != 0 || m.Authoritative || m.RecursionAvailable {
			t.Fatalf("%s: %v", name, m)
		}
	}
	if m := ask(t, New(), udp("203.0.113.5"), "shop.lb.example.com", mdns.TypeA); m.Rcode != mdns.RcodeRefused {
		t.Fatalf("with no zones: %v", m)
	}
}

func TestNoDataForIPv6(t *testing.T) {
	m := ask(t, server(), udp("2001:db8::5"), "shop.lb.example.com", mdns.TypeAAAA)
	if m.Rcode != mdns.RcodeSuccess || len(m.Answer) != 0 || len(m.Ns) != 1 {
		t.Fatalf("AAAA with IPv4 servers only must be empty, not missing: %v", m)
	}
}

func TestAllDownAnswersAll(t *testing.T) {
	s := server()
	s.Healthy = func(ip netip.Addr) bool { return ip != netip.MustParseAddr("192.0.2.10") }
	if got := addresses(ask(t, s, udp("203.0.113.5"), "shop.lb.example.com", mdns.TypeA)); len(got) != 1 || got[0] != "198.51.100.10" {
		t.Fatalf("one down: %v", got)
	}
	s.Healthy = func(netip.Addr) bool { return false }
	if got := addresses(ask(t, s, udp("203.0.113.5"), "shop.lb.example.com", mdns.TypeA)); len(got) != 2 {
		t.Fatalf("all down: %v", got)
	}
}

func subnetOf(m *mdns.Msg) *mdns.EDNS0_SUBNET {
	if opt := m.IsEdns0(); opt != nil {
		for _, o := range opt.Option {
			if e, ok := o.(*mdns.EDNS0_SUBNET); ok {
				return e
			}
		}
	}
	return nil
}

func TestSubnetIsEchoed(t *testing.T) {
	s := server()
	with := func(q *mdns.Msg) {
		q.SetEdns0(1232, false)
		opt := q.IsEdns0()
		opt.Option = append(opt.Option, &mdns.EDNS0_SUBNET{Code: mdns.EDNS0SUBNET, Family: 1, SourceNetmask: 24, Address: net.ParseIP("203.0.113.0").To4()})
	}
	for _, tc := range []struct {
		name  string
		qtype uint16
		scope uint8
	}{
		{"shop.lb.example.com", mdns.TypeA, 24},
		{"shop.lb.example.com", mdns.TypeAAAA, 24},
		{"nothing.lb.example.com", mdns.TypeA, 0},
		{"lb.example.com", mdns.TypeNS, 0},
		{"google.com", mdns.TypeA, 0},
	} {
		e := subnetOf(ask(t, s, udp("198.51.100.200"), tc.name, tc.qtype, with))
		if e == nil || e.SourceNetmask != 24 || e.SourceScope != tc.scope || e.Address.String() != "203.0.113.0" {
			t.Fatalf("%s %d: %+v", tc.name, tc.qtype, e)
		}
	}
	if m := ask(t, s, udp("203.0.113.5"), "shop.lb.example.com", mdns.TypeA); m.IsEdns0() != nil {
		t.Fatal("no EDNS in, none out")
	}
}

func TestFloodIsLimited(t *testing.T) {
	s := server()
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }
	full := func(from net.Addr, n int) (answered, truncated int) {
		for range n {
			m := ask(t, s, from, "shop.lb.example.com", mdns.TypeA)
			switch {
			case m.Truncated && len(m.Answer) == 0:
				truncated++
			case len(m.Answer) > 0:
				answered++
			}
		}
		return answered, truncated
	}
	if a, tr := full(udp("203.0.113.5"), 30); a != 20 || tr != 10 {
		t.Fatalf("one sender: %d answered, %d truncated", a, tr)
	}
	// The same /24 shares the limit; another does not.
	if a, _ := full(udp("203.0.113.99"), 5); a != 0 {
		t.Fatalf("same network: %d answered", a)
	}
	if a, _ := full(udp("203.0.114.5"), 5); a != 5 {
		t.Fatalf("another network: %d answered", a)
	}
	// A truncated resolver retries over TCP, whose sender can't be forged.
	if a, _ := full(&net.TCPAddr{IP: net.ParseIP("203.0.113.5"), Port: 4000}, 30); a != 30 {
		t.Fatalf("tcp: %d answered", a)
	}
	now = now.Add(time.Second)
	if a, _ := full(udp("203.0.113.5"), 5); a != 5 {
		t.Fatalf("a second later: %d answered", a)
	}
}

func TestListensOverUDPAndTCP(t *testing.T) {
	s := server()
	addr, err := s.Listen([]netip.Addr{netip.MustParseAddr("127.0.0.1")}, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, network := range []string{"udp", "tcp"} {
		q := new(mdns.Msg)
		q.SetQuestion("shop.lb.example.com.", mdns.TypeA)
		m, _, err := (&mdns.Client{Net: network, Timeout: 2 * time.Second}).Exchange(q, addr[0])
		if err != nil || len(m.Answer) != 2 {
			t.Fatalf("%s: %v %v", network, m, err)
		}
	}
}
