package geodns

import (
	"net"
	"net/netip"
	"testing"
	"time"

	mdns "github.com/miekg/dns"
)

// The bare subdomain is the default load balancers'.
func TestApexAnswersTheDefaultBalancers(t *testing.T) {
	s := New()
	z := zones[0]
	z.Pools = append([]Pool{{Name: "", Targets: []Target{{IP: netip.MustParseAddr("192.0.2.77")}}}}, z.Pools...)
	s.Update([]Zone{z})
	if got := addresses(ask(t, s, udp("203.0.113.5"), "lb.example.com", mdns.TypeA)); len(got) != 1 || got[0] != "192.0.2.77" {
		t.Fatalf("apex A: %v", got)
	}
	if m := ask(t, s, udp("203.0.113.5"), "lb.example.com", mdns.TypeNS); len(m.Answer) != 2 {
		t.Fatalf("apex NS: %v", m)
	}
}

// Certificate challenges are the controller's to answer.
func TestChallengeZonesAreForwarded(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	up := &mdns.Server{PacketConn: pc, Handler: mdns.HandlerFunc(func(w mdns.ResponseWriter, q *mdns.Msg) {
		m := new(mdns.Msg)
		m.SetReply(q)
		m.Authoritative = true
		m.Answer = []mdns.RR{&mdns.TXT{Hdr: mdns.RR_Header{Name: q.Question[0].Name, Rrtype: mdns.TypeTXT, Class: mdns.ClassINET, Ttl: 1}, Txt: []string{"token"}}}
		_ = w.WriteMsg(m)
	})}
	go func() { _ = up.ActivateAndServe() }()
	t.Cleanup(func() { _ = up.Shutdown() })

	s := server()
	// One under our zone, and the older sslip.io one, which is not.
	s.Forward([]string{"acme.lb.example.com", "_acme-challenge.192-0-2-1.sslip.io"}, pc.LocalAddr().String())
	for _, name := range []string{"x1.acme.lb.example.com", "acme.lb.example.com", "Y._acme-challenge.192-0-2-1.sslip.io"} {
		m := ask(t, s, udp("203.0.113.5"), name, mdns.TypeTXT)
		if len(m.Answer) != 1 || !m.Authoritative || m.Rcode != mdns.RcodeSuccess {
			t.Fatalf("%s: %v", name, m)
		}
	}
	if m := ask(t, s, udp("203.0.113.5"), "other.sslip.io", mdns.TypeTXT); m.Rcode != mdns.RcodeRefused {
		t.Fatalf("not ours: %v", m)
	}
	// The controller being away is a server failure, not "no such record".
	_ = up.Shutdown()
	s.forwardTimeout = 200 * time.Millisecond
	if m := ask(t, s, udp("203.0.113.5"), "x1.acme.lb.example.com", mdns.TypeTXT); m.Rcode != mdns.RcodeServerFailure {
		t.Fatalf("controller away: %v", m)
	}
}
