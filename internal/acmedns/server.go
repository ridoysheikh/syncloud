// Package acmedns answers DNS-01 challenges for one zone under sslip.io, so any
// domain can renew wildcard certificates with a single CNAME.
package acmedns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/ridoysheikh/syncloud/internal/hostaddr"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// SettingKey holds the configuration (JSON) in the settings table.
const SettingKey = "acme_dns"

// DefaultListen is where the server listens (UDP and TCP).
const DefaultListen = ":53"

// Config is the zone the server answers for, the name server host that
// points at it, and the controller's public address. ForIP makes it.
type Config struct {
	Zone string `json:"zone"` // _acme-challenge.203-0-113-9.sslip.io ("" = off)
	NS   string `json:"ns"`   // 203-0-113-9.sslip.io: the host sslip.io delegates the zone to
	IP   string `json:"ip"`   // the controller's public address
	// Pinned: the address was given by hand (NAT): it is not followed.
	Pinned bool `json:"pinned,omitempty"`
}

// SslipSuffix is the wildcard DNS service whose _acme-challenge delegation
// the zone relies on.
const SslipSuffix = "sslip.io"

// ForIP is the configuration for a public address: the zone sslip.io
// delegates to it, with nothing to create at any DNS host.
func ForIP(ip string) Config {
	host := strings.NewReplacer(".", "-", ":", "-").Replace(strings.TrimSpace(ip)) + "." + SslipSuffix
	return Config{Zone: "_acme-challenge." + host, NS: host, IP: strings.TrimSpace(ip)}
}

// IsSslip reports whether a configuration is the sslip.io form of ForIP
// (an older one may be a zone under one of the person's domains).
func IsSslip(c Config) bool {
	f := ForIP(c.IP)
	return c.Zone != "" && c.Zone == f.Zone && c.NS == f.NS
}

// Status is what the server is doing.
type Status struct {
	Config
	Enabled   bool   `json:"enabled"`
	Listen    string `json:"listen"`
	Listening bool   `json:"listening"`
	// Addresses it listens on: Listen itself, or for a wildcard each address
	// of the server's own (hostaddr).
	Addresses []string `json:"addresses,omitempty"`
	Error     string   `json:"error,omitempty"`
	Records   int      `json:"records"`
	// Delegated is the challenge zone under the delegated subdomain.
	Delegated string `json:"delegated,omitempty"`
}

// Server is the challenge server.
type Server struct {
	st  *store.Store
	log *slog.Logger
	now func() time.Time
	// Listen is the address for UDP and TCP; empty means DefaultListen.
	Listen string
	// Addresses are what a wildcard Listen stands for.
	Addresses func() []netip.Addr

	// deleg is the zone under a delegated subdomain.
	deleg   Delegation
	private []*mdns.Server
	privAt  string

	mu        sync.Mutex
	cfg       Config
	servers   []*mdns.Server // UDP and TCP for each address
	addrs     []string       // where it listens
	listening bool
	err       string
}

// Delegation is the challenge zone under a delegated subdomain: the name
// servers of the subdomain pass its queries on to Private.
type Delegation struct {
	Zone string // acme.lb.example.com ("" none)
	NS   string // the subdomain's first name server
	// Private is where the name servers reach this server ("" nowhere).
	Private string
	// Yield leaves port 53 alone: a name server runs on this host.
	Yield bool
}

// Delegate sets the delegated zone; the same one again changes nothing.
func (s *Server) Delegate(d Delegation) {
	s.mu.Lock()
	same := s.deleg == d && (d.Private == "" || s.privAt != "")
	cfg := s.cfg
	s.deleg = d
	s.mu.Unlock()
	if !same {
		s.apply(cfg)
	}
}

// Zones are the zones answered, the one new challenges should use first.
func (s *Server) Zones() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	if s.deleg.Zone != "" {
		out = append(out, s.deleg.Zone)
	}
	if s.cfg.Zone != "" {
		out = append(out, s.cfg.Zone)
	}
	return out
}

// PrivateAddr is where the name servers reach this server ("" nowhere).
func (s *Server) PrivateAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.privAt
}

// New makes a server that is off until Load or Configure gives it a zone.
func New(st *store.Store, log *slog.Logger, listen string) *Server {
	return &Server{st: st, log: log, now: time.Now, Listen: listen}
}

func (s *Server) listen() string {
	if s.Listen == "" {
		return DefaultListen
	}
	return s.Listen
}

// Load reads the saved configuration and starts listening if a zone is set.
func (s *Server) Load(ctx context.Context) error {
	raw, ok, err := s.st.GetSetting(ctx, SettingKey)
	if err != nil {
		return err
	}
	var c Config
	if ok && json.Unmarshal([]byte(raw), &c) != nil {
		return errors.New("the saved challenge server settings are unreadable")
	}
	if _, err := s.st.PruneAcmeDNSRecords(ctx, s.now().Add(-8*24*time.Hour)); err != nil {
		s.log.Warn("prune challenge records", "err", err)
	}
	s.apply(c)
	return nil
}

// ValidConfig checks a configuration (an empty zone switches the server off).
func ValidConfig(c Config) error {
	if c.Zone == "" {
		return nil
	}
	if err := validName(c.Zone); err != nil {
		return fmt.Errorf("zone: %w", err)
	}
	if err := validName(c.NS); err != nil {
		return fmt.Errorf("ns: %w", err)
	}
	if ip := net.ParseIP(c.IP); ip == nil {
		return fmt.Errorf("ip: %q is not an IP address", c.IP)
	}
	return nil
}

func validName(n string) error {
	if n == "" || len(n) > 253 || strings.Count(n, ".") < 1 || n != strings.ToLower(n) {
		return fmt.Errorf("%q must be a lowercase name like acme.example.com", n)
	}
	for _, l := range strings.Split(n, ".") {
		if l == "" || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return fmt.Errorf("%q has an invalid label", n)
		}
		for _, r := range l {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return fmt.Errorf("%q: only letters, digits, hyphens and underscores", n)
			}
		}
	}
	return nil
}

// Configure saves a configuration and (re)starts or stops the listeners.
// A listen failure does not fail the call: it is shown in the status.
func (s *Server) Configure(ctx context.Context, c Config) error {
	if err := ValidConfig(c); err != nil {
		return err
	}
	if c.Zone == "" {
		if err := s.st.DeleteSetting(ctx, SettingKey); err != nil {
			return err
		}
	} else {
		raw, _ := json.Marshal(c)
		if err := s.st.SetSetting(ctx, SettingKey, string(raw)); err != nil {
			return err
		}
	}
	s.apply(c)
	return nil
}

func (s *Server) apply(c Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
	s.cfg, s.err = c, ""
	s.bindPrivateLocked()
	s.bindMainLocked()
	if s.err != "" {
		s.log.Warn("challenge server", "err", s.err)
	}
}

// bindMainLocked listens where the server does not yet.
func (s *Server) bindMainLocked() {
	if s.cfg.Zone == "" || s.deleg.Yield {
		return
	}
	listen := s.listen()
	var err error
	// A wildcard would take the address the agent's DNS needs, and fail beside
	// systemd-resolved, so it stands for each address of the server's own.
	if host, port, perr := net.SplitHostPort(listen); perr == nil && (host == "" || host == "0.0.0.0" || host == "::") {
		err = s.bindEachLocked(port)
	} else if len(s.addrs) == 0 {
		err = s.bindLocked(listen)
	}
	if len(s.addrs) == 0 {
		if err != nil {
			s.err = err.Error()
		}
		return
	}
	if !s.listening {
		s.log.Info("challenge server listening", "zone", s.cfg.Zone, "addr", strings.Join(s.addrs, ", "))
	}
	s.listening = true
}

// bindEachLocked listens on every address of the server's own that it does
// not have yet. It fails only when it has none.
func (s *Server) bindEachLocked(port string) error {
	addresses := s.Addresses
	if addresses == nil {
		addresses = hostaddr.Addresses
	}
	var errs []error
	for _, a := range addresses() {
		ip := a.String()
		if slices.ContainsFunc(s.addrs, func(on string) bool { return strings.HasPrefix(on, ip+":") }) {
			continue
		}
		if err := s.bindLocked(net.JoinHostPort(ip, port)); err != nil {
			errs = append(errs, err)
		}
	}
	if len(s.addrs) > 0 {
		return nil
	}
	if len(errs) == 0 {
		return fmt.Errorf("this server has no address to listen on port %s", port)
	}
	return errors.Join(errs...)
}

// bindLocked listens on one address over UDP and TCP.
func (s *Server) bindLocked(addr string) error {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return fmt.Errorf("cannot listen on %s: %w", addr, err)
	}
	ln, err := net.Listen("tcp", pc.LocalAddr().String())
	if err != nil {
		_ = pc.Close()
		return fmt.Errorf("cannot listen on tcp %s: %w", pc.LocalAddr(), err)
	}
	udp := &mdns.Server{PacketConn: pc, Handler: mdns.HandlerFunc(s.serve)}
	tcp := &mdns.Server{Listener: ln, Handler: mdns.HandlerFunc(s.serve)}
	started := make(chan struct{}, 2)
	udp.NotifyStartedFunc = func() { started <- struct{}{} }
	tcp.NotifyStartedFunc = func() { started <- struct{}{} }
	go func() { _ = udp.ActivateAndServe() }()
	go func() { _ = tcp.ActivateAndServe() }()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
		}
	}
	s.servers = append(s.servers, udp, tcp)
	s.addrs = append(s.addrs, pc.LocalAddr().String())
	return nil
}

// bindPrivateLocked listens for what the subdomain's name servers pass on.
func (s *Server) bindPrivateLocked() {
	d := s.deleg
	if d.Private == "" || d.Zone == "" && !d.Yield {
		return
	}
	main, addrs := len(s.servers), len(s.addrs)
	if err := s.bindLocked(d.Private); err != nil {
		s.err = "private address: " + err.Error()
		return
	}
	s.private, s.privAt = slices.Clone(s.servers[main:]), s.addrs[addrs]
	s.servers, s.addrs = s.servers[:main], s.addrs[:addrs]
	// The name server on this host answers port 53 and passes queries here.
	s.listening = s.listening || d.Yield
}

func (s *Server) stopMainLocked() {
	for _, srv := range s.servers {
		_ = srv.Shutdown()
	}
	s.servers, s.addrs, s.listening = nil, nil, false
}

func (s *Server) stopLocked() {
	s.stopMainLocked()
	for _, srv := range s.private {
		_ = srv.Shutdown()
	}
	s.private, s.privAt = nil, ""
}

// Refresh listens where it could not before: an address that appeared after
// the start, such as the private network's, or one another process let go of.
func (s *Server) Refresh() {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.err
	s.err = ""
	if len(s.private) == 0 {
		s.bindPrivateLocked()
	}
	s.bindMainLocked()
	if s.err != "" && s.err != was {
		s.log.Warn("challenge server", "err", s.err)
	}
}

// Run keeps the listeners up to date until ctx ends.
func (s *Server) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Refresh()
		}
	}
}

// Close stops the server.
func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
}

// Addr is the first address the server listens on ("" when it does not).
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.addrs) == 0 {
		return ""
	}
	return s.addrs[0]
}

// Enabled reports whether a zone is configured (the server may still have
// failed to listen: Status says so).
func (s *Server) Enabled() bool {
	return s.Zone() != ""
}

// Zone is the zone new challenges should use ("" when off).
func (s *Server) Zone() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deleg.Zone != "" {
		return s.deleg.Zone
	}
	return s.cfg.Zone
}

// Config is the current configuration.
func (s *Server) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// Status describes the server.
func (s *Server) Status(ctx context.Context) Status {
	s.mu.Lock()
	st := Status{Config: s.cfg, Enabled: s.cfg.Zone != "", Listen: s.listen(), Listening: s.listening, Error: s.err, Addresses: append([]string(nil), s.addrs...), Delegated: s.deleg.Zone}
	s.mu.Unlock()
	if n, err := s.st.CountAcmeDNSRecords(ctx); err == nil {
		st.Records = n
	}
	return st
}

// ErrOff means the server has no zone.
var ErrOff = errors.New("the challenge server is off")

func (s *Server) inZone(name string) (string, error) {
	zones := s.Zones()
	if len(zones) == 0 {
		return "", ErrOff
	}
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	// The apex too: it is the challenge name of *.<ip>.sslip.io itself.
	for _, zone := range zones {
		if name == zone || strings.HasSuffix(name, "."+zone) {
			return name, nil
		}
	}
	return "", fmt.Errorf("%q is not a name inside the challenge zone %s", name, zones[0])
}

// Put stores a TXT value to answer at a name inside the zone and returns
// what to hand to Delete.
func (s *Server) Put(ctx context.Context, name, value string) (string, error) {
	n, err := s.inZone(name)
	if err != nil {
		return "", err
	}
	if value == "" || len(value) > 255 || strings.Contains(value, "|") {
		return "", errors.New("a challenge value is 1 to 255 characters")
	}
	if err := s.st.PutAcmeDNSRecord(ctx, n, value, s.now().UTC()); err != nil {
		return "", err
	}
	return n + "|" + value, nil
}

// Delete removes a value stored by Put.
func (s *Server) Delete(ctx context.Context, id string) error {
	n, v, ok := strings.Cut(id, "|")
	if !ok {
		return nil
	}
	return s.st.DeleteAcmeDNSRecord(ctx, n, v)
}

// values are the TXT values at a name. A label under one challenge zone also
// answers under the other: a CNAME made before the subdomain was delegated
// still points at the older one.
func (s *Server) values(ctx context.Context, name string, zones ...string) ([]string, error) {
	vals, err := s.st.AcmeDNSValues(ctx, name)
	if err != nil || len(vals) > 0 {
		return vals, err
	}
	for _, zone := range zones {
		label, ok := strings.CutSuffix(name, "."+zone)
		if zone == "" || !ok {
			continue
		}
		for _, other := range zones {
			if other == "" || other == zone {
				continue
			}
			if vals, err = s.st.AcmeDNSValues(ctx, label+"."+other); err != nil || len(vals) > 0 {
				return vals, err
			}
		}
	}
	return nil, nil
}

// serve answers one query.
func (s *Server) serve(w mdns.ResponseWriter, q *mdns.Msg) {
	m := new(mdns.Msg)
	m.SetReply(q)
	s.mu.Lock()
	cfg, d := s.cfg, s.deleg
	s.mu.Unlock()
	own := cfg.Zone
	if len(q.Question) != 1 {
		m.Rcode = mdns.RcodeRefused
		_ = w.WriteMsg(m)
		return
	}
	qn := strings.ToLower(strings.TrimSuffix(q.Question[0].Name, "."))
	within := func(zone string) bool { return zone != "" && (qn == zone || strings.HasSuffix(qn, "."+zone)) }
	switch {
	case within(d.Zone):
		cfg = Config{Zone: d.Zone, NS: d.NS}
	case !within(cfg.Zone):
		m.Rcode = mdns.RcodeRefused // not ours: never an open resolver
		_ = w.WriteMsg(m)
		return
	}
	m.Authoritative = true
	hdr := func(t uint16, ttl uint32) mdns.RR_Header {
		return mdns.RR_Header{Name: q.Question[0].Name, Rrtype: t, Class: mdns.ClassINET, Ttl: ttl}
	}
	soa := &mdns.SOA{Hdr: mdns.RR_Header{Name: mdns.Fqdn(cfg.Zone), Rrtype: mdns.TypeSOA, Class: mdns.ClassINET, Ttl: 60},
		Ns: mdns.Fqdn(cfg.NS), Mbox: mdns.Fqdn("hostmaster." + cfg.Zone), Serial: uint32(s.now().Unix()), Refresh: 3600, Retry: 600, Expire: 86400, Minttl: 1}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	switch q.Question[0].Qtype {
	case mdns.TypeTXT:
		vals, err := s.values(ctx, qn, d.Zone, own)
		if err != nil {
			m.Rcode = mdns.RcodeServerFailure
			break
		}
		for _, v := range vals {
			m.Answer = append(m.Answer, &mdns.TXT{Hdr: hdr(mdns.TypeTXT, 1), Txt: []string{v}})
		}
		if len(vals) == 0 {
			m.Ns = append(m.Ns, soa)
			if qn != cfg.Zone {
				m.Rcode = mdns.RcodeNameError
			}
		}
	case mdns.TypeNS:
		if qn == cfg.Zone {
			m.Answer = append(m.Answer, &mdns.NS{Hdr: hdr(mdns.TypeNS, 300), Ns: mdns.Fqdn(cfg.NS)})
		} else {
			m.Ns = append(m.Ns, soa)
		}
	case mdns.TypeSOA:
		if qn == cfg.Zone {
			m.Answer = append(m.Answer, soa)
		} else {
			m.Ns = append(m.Ns, soa)
		}
	default:
		m.Ns = append(m.Ns, soa)
	}
	_ = w.WriteMsg(m)
}
