package geodns

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	mdns "github.com/miekg/dns"
)

const (
	// answerTTL is how long an address may be cached: a failed load balancer
	// is gone from resolvers this long after it is taken out.
	answerTTL = 30
	zoneTTL   = 300
	// udpSize is the largest UDP reply offered (no fragmentation).
	udpSize = 1232
)

// Server is a name server for the delegated zones.
type Server struct {
	// Healthy reports whether a load balancer answers; nil: all do.
	Healthy func(netip.Addr) bool
	// Locate says where an address is; nil: nothing is known.
	Locate func(netip.Addr) (Location, bool)
	// Rand is a number in [0,1) for each answer, to name the second-best
	// region now and then; nil: never.
	Rand func() float64

	now   func() time.Time
	limit limiter

	// Names under these zones are answered by the controller (Forward).
	forward        []string
	forwardTo      string
	forwardTimeout time.Duration

	mu      sync.RWMutex
	zones   []Zone
	times   *Times
	servers []*mdns.Server
}

// New makes a server with no zones: it refuses everything.
func New() *Server { return &Server{now: time.Now, forwardTimeout: 3 * time.Second} }

// Update replaces the zones.
func (s *Server) Update(z []Zone) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.zones = z
}

// UpdateTimes replaces the measured round-trip times.
func (s *Server) UpdateTimes(t *Times) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.times = t
}

// Forward passes queries for names in these zones to the DNS server at to
// (the controller's certificate challenge server).
func (s *Server) Forward(zones []string, to string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forward, s.forwardTo = nil, to
	for _, z := range zones {
		s.forward = append(s.forward, canonical(z))
	}
}

func (s *Server) forwards(name string) (to string, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, z := range s.forward {
		if name == z || strings.HasSuffix(name, "."+z) {
			return s.forwardTo, true
		}
	}
	return "", false
}

// relay asks the server at to and passes its reply on.
func (s *Server) relay(m, q *mdns.Msg, to string) {
	ask := new(mdns.Msg)
	ask.SetQuestion(q.Question[0].Name, q.Question[0].Qtype)
	c := &mdns.Client{Timeout: s.forwardTimeout}
	got, _, err := c.Exchange(ask, to)
	if err == nil && got.Truncated {
		c.Net = "tcp"
		got, _, err = c.Exchange(ask, to)
	}
	if err != nil {
		m.Rcode = mdns.RcodeServerFailure
		return
	}
	m.Rcode, m.Authoritative, m.Answer, m.Ns = got.Rcode, got.Authoritative, got.Answer, got.Ns
}

// Listen serves UDP and TCP on each address, and returns where it listens.
// An address whose port is held by another server is left out; it fails only
// when none can be had.
func (s *Server) Listen(addrs []netip.Addr, port int) ([]string, error) {
	s.Close()
	var out []string
	var errs []error
	for _, a := range addrs {
		addr := net.JoinHostPort(a.String(), strconv.Itoa(port))
		pc, err := net.ListenPacket("udp", addr)
		if err != nil {
			if !errors.Is(err, syscall.EADDRNOTAVAIL) {
				errs = append(errs, fmt.Errorf("cannot listen on %s: %w", addr, err))
			}
			continue
		}
		ln, err := net.Listen("tcp", pc.LocalAddr().String())
		if err != nil {
			_ = pc.Close()
			errs = append(errs, fmt.Errorf("cannot listen on tcp %s: %w", pc.LocalAddr(), err))
			continue
		}
		s.serveOn(&mdns.Server{PacketConn: pc, Handler: s}, &mdns.Server{Listener: ln, Handler: s})
		out = append(out, pc.LocalAddr().String())
	}
	if len(out) == 0 {
		if len(errs) == 0 {
			errs = append(errs, errors.New("this server has no address to listen on"))
		}
		return nil, errors.Join(errs...)
	}
	return out, nil
}

func (s *Server) serveOn(servers ...*mdns.Server) {
	for _, srv := range servers {
		started := make(chan struct{})
		srv.NotifyStartedFunc = func() { close(started) }
		go func() { _ = srv.ActivateAndServe() }()
		select {
		case <-started:
		case <-time.After(3 * time.Second):
		}
		s.mu.Lock()
		s.servers = append(s.servers, srv)
		s.mu.Unlock()
	}
}

// Close stops listening.
func (s *Server) Close() {
	s.mu.Lock()
	servers := s.servers
	s.servers = nil
	s.mu.Unlock()
	for _, srv := range servers {
		_ = srv.Shutdown()
	}
}

// ServeDNS answers one query.
func (s *Server) ServeDNS(w mdns.ResponseWriter, q *mdns.Msg) {
	m := new(mdns.Msg)
	m.SetReply(q)
	size := mdns.MinMsgSize
	var subnet *mdns.EDNS0_SUBNET
	if opt := q.IsEdns0(); opt != nil {
		size = max(size, min(int(opt.UDPSize()), udpSize))
		m.SetEdns0(udpSize, false)
		if opt.Version() != 0 {
			m.Rcode = mdns.RcodeBadVers
			_ = w.WriteMsg(m)
			return
		}
		for _, o := range opt.Option {
			if e, ok := o.(*mdns.EDNS0_SUBNET); ok {
				// Echoed in every reply, or some resolvers stop sending it
				// (RFC 7871). Scope 0: the reply is the same for everybody.
				subnet = &mdns.EDNS0_SUBNET{Code: mdns.EDNS0SUBNET, Family: e.Family, SourceNetmask: e.SourceNetmask, Address: e.Address}
				reply := m.IsEdns0()
				reply.Option = append(reply.Option, subnet)
			}
		}
	}
	_, tcp := w.RemoteAddr().(*net.TCPAddr)
	resolver := addrOf(w.RemoteAddr())
	if !tcp && resolver.IsValid() && !s.limit.allow(resolver, s.now()) {
		m.Truncated = true
		_ = w.WriteMsg(m)
		return
	}
	s.answer(m, q, subnet, resolver)
	if !tcp {
		m.Truncate(size)
	}
	_ = w.WriteMsg(m)
}

func addrOf(a net.Addr) netip.Addr {
	var ip net.IP
	switch a := a.(type) {
	case *net.UDPAddr:
		ip = a.IP
	case *net.TCPAddr:
		ip = a.IP
	}
	out, _ := netip.AddrFromSlice(ip)
	return out.Unmap()
}

func (s *Server) answer(m, q *mdns.Msg, subnet *mdns.EDNS0_SUBNET, resolver netip.Addr) {
	if q.Opcode != mdns.OpcodeQuery {
		m.Rcode = mdns.RcodeNotImplemented
		return
	}
	if len(q.Question) != 1 || q.Question[0].Qclass != mdns.ClassINET {
		m.Rcode = mdns.RcodeRefused
		return
	}
	question := q.Question[0]
	name := canonical(question.Name)
	if to, ok := s.forwards(name); ok {
		s.relay(m, q, to)
		return
	}
	s.mu.RLock()
	zone, ours := zoneOf(s.zones, name)
	s.mu.RUnlock()
	if !ours {
		m.Rcode = mdns.RcodeRefused // never an open resolver
		return
	}
	m.Authoritative = true
	header := func(owner string, t uint16, ttl uint32) mdns.RR_Header {
		return mdns.RR_Header{Name: owner, Rrtype: t, Class: mdns.ClassINET, Ttl: ttl}
	}
	address := func(a netip.Addr) {
		switch {
		case a.Is4() && question.Qtype == mdns.TypeA:
			m.Answer = append(m.Answer, &mdns.A{Hdr: header(question.Name, mdns.TypeA, answerTTL), A: a.AsSlice()})
		case a.Is6() && question.Qtype == mdns.TypeAAAA:
			m.Answer = append(m.Answer, &mdns.AAAA{Hdr: header(question.Name, mdns.TypeAAAA, answerTTL), AAAA: a.AsSlice()})
		}
	}
	soa := func() *mdns.SOA {
		primary := zone.Name
		if len(zone.NameServers) > 0 {
			primary = canonical(zone.NameServers[0].Host)
		}
		return &mdns.SOA{Hdr: header(mdns.Fqdn(zone.Name), mdns.TypeSOA, answerTTL), Ns: mdns.Fqdn(primary),
			Mbox: mdns.Fqdn("hostmaster." + zone.Name), Serial: uint32(s.now().Unix()), Refresh: 3600, Retry: 600, Expire: 86400, Minttl: answerTTL}
	}

	pool, isPool := zone.pool(name)
	hosts, isHost := zone.hosts(name)
	wantsAddress := question.Qtype == mdns.TypeA || question.Qtype == mdns.TypeAAAA
	switch {
	case isPool && (wantsAddress || name != zone.Name):
		if wantsAddress {
			var sent netip.Addr
			if subnet != nil && subnet.SourceNetmask > 0 {
				sent, _ = netip.AddrFromSlice(subnet.Address)
			}
			var at Location
			known := false
			visitor := visitorOf(sent.Unmap(), resolver)
			if s.Locate != nil {
				at, known = s.Locate(visitor)
			}
			s.mu.RLock()
			ms := s.times.of(visitor)
			s.mu.RUnlock()
			explore := s.Rand != nil && s.Rand() < exploreShare
			for _, a := range pick(pool, question.Qtype == mdns.TypeAAAA, at, known, s.Healthy, ms, explore) {
				address(a)
			}
			if subnet != nil {
				subnet.SourceScope = subnet.SourceNetmask // this reply is for that network
			}
		}
	case isHost:
		for _, a := range hosts {
			address(a)
		}
	case name == zone.Name:
		switch question.Qtype {
		case mdns.TypeNS:
			for _, ns := range zone.NameServers {
				m.Answer = append(m.Answer, &mdns.NS{Hdr: header(question.Name, mdns.TypeNS, zoneTTL), Ns: mdns.Fqdn(canonical(ns.Host))})
			}
		case mdns.TypeSOA:
			m.Answer = append(m.Answer, soa())
		}
	case !zone.within(name):
		m.Rcode = mdns.RcodeNameError
	}
	if len(m.Answer) == 0 {
		m.Ns = append(m.Ns, soa())
	}
}
