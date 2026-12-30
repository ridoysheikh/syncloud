// Package globaldns is the controller's side of the delegated subdomain
// (Phase 30e): which servers answer for it, what they answer with, and the
// records that hand it to them. The answering itself is internal/geodns, on
// each name server.
package globaldns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/geodns"
	"github.com/ridoysheikh/syncloud/internal/store"
)

const (
	// SettingKey holds the configuration (JSON) in the settings table.
	SettingKey = "global_dns"
	// Feature is what an agent that can be a name server says in its Hello
	// (netcfg.Feature).
	Feature = "geodns"
	// tablePart keeps each message well under gRPC's limit.
	tablePart = 1 << 20
	every     = 10 * time.Second
	// timesEvery: how often the measured times are worked out.
	timesEvery = 5 * time.Minute
)

// Config is the delegated subdomain and the servers that answer for it. An
// empty zone: off.
type Config struct {
	Zone        string   `json:"zone"`
	NameServers []string `json:"nameServers"` // node names, in NS order
}

// Node is a server of the cluster.
type Node struct {
	ID, Name     string
	Region, Zone string
	IP           netip.Addr // public
	LoadBalancer bool
}

// Pool is the addresses behind one name; the one named "" is the subdomain's
// own.
type Pool struct {
	Home string // the project's home region ("": none)
	Name string
	IPs  []netip.Addr
}

// Record is a DNS record to create at the parent domain's DNS host.
type Record struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
}

// Manager keeps the name servers supplied.
type Manager struct {
	Nodes func(context.Context) []Node
	Pools func(context.Context) []Pool
	Send  func(nodeID string, msg *agentv1.ConnectResponse) error
	// Table is the location table and its month ("" none).
	Table func() ([]byte, string)
	// Challenge is the certificate challenge zones the name servers pass on,
	// and where to.
	Challenge func() (zones []string, to string)
	// Apply brings the controller's own part (the challenge server, the
	// firewall) in line with the configuration; it is called often.
	Apply func(Config)
	Now   func() time.Time

	st   *store.Store
	log  *slog.Logger
	kick chan struct{}

	mu       sync.Mutex
	cfg      Config
	sessions map[string]*session
	version  string // the table parsed below
	table    *geodns.Table

	// Measured times (Phase 30e), worked out now and then.
	recorder *geodns.Recorder
	times    *agentv1.MeasuredTimes // nil: nothing measured
	timesAt  time.Time
}

// session is what a connected agent has been told.
type session struct {
	sent  *agentv1.DNSZones
	table string
	times *agentv1.MeasuredTimes
}

func New(st *store.Store, log *slog.Logger) *Manager {
	m := &Manager{Now: time.Now, st: st, log: log, kick: make(chan struct{}, 1), sessions: map[string]*session{}, recorder: geodns.NewRecorder()}
	m.recorder.Now = func() time.Time { return m.Now() }
	return m
}

// Load reads the saved configuration.
func (m *Manager) Load(ctx context.Context) error {
	raw, ok, err := m.st.GetSetting(ctx, SettingKey)
	if err != nil || !ok {
		return err
	}
	var c Config
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return errors.New("the saved global DNS settings are unreadable")
	}
	m.mu.Lock()
	m.cfg = c
	m.mu.Unlock()
	return nil
}

func (m *Manager) Config() Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Config{Zone: m.cfg.Zone, NameServers: slices.Clone(m.cfg.NameServers)}
}

// Enabled reports whether a subdomain is set.
func (m *Manager) Enabled() bool { return m.Config().Zone != "" }

// IsNameServer reports whether a node answers for the subdomain.
func (m *Manager) IsNameServer(node string) bool {
	c := m.Config()
	return c.Zone != "" && slices.Contains(c.NameServers, node)
}

func checkZone(zone string) error {
	labels := strings.Split(zone, ".")
	if len(zone) > 200 || len(labels) < 3 {
		return fmt.Errorf("zone: give a subdomain such as lb.example.com (%q)", zone)
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") ||
			strings.Trim(l, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return fmt.Errorf("zone: %q is not a domain name", zone)
		}
	}
	return nil
}

// Configure saves the subdomain and its name servers; an empty zone turns it
// off.
func (m *Manager) Configure(ctx context.Context, c Config) error {
	c.Zone = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(c.Zone), "."))
	if c.Zone == "" {
		if err := m.st.DeleteSetting(ctx, SettingKey); err != nil {
			return err
		}
		c = Config{}
	} else {
		if err := checkZone(c.Zone); err != nil {
			return err
		}
		if len(c.NameServers) == 0 {
			return errors.New("choose at least one name server")
		}
		nodes := m.Nodes(ctx)
		seen := map[string]bool{}
		for _, name := range c.NameServers {
			i := slices.IndexFunc(nodes, func(n Node) bool { return n.Name == name })
			switch {
			case i < 0:
				return fmt.Errorf("no server is called %q", name)
			case !nodes[i].IP.Is4():
				return fmt.Errorf("%s has no public IPv4 address: it cannot be a name server", name)
			case seen[name]:
				return fmt.Errorf("%s is listed twice", name)
			}
			seen[name] = true
		}
		raw, _ := json.Marshal(c)
		if err := m.st.SetSetting(ctx, SettingKey, string(raw)); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.cfg = c
	m.mu.Unlock()
	m.Kick()
	return nil
}

// Host is the i-th name server's name: beside the subdomain, not under it, so
// that the records need no glue.
func Host(zone string, i int) string {
	label, parent, _ := strings.Cut(zone, ".")
	return fmt.Sprintf("%s-ns%d.%s", label, i+1, parent)
}

// nameServer is a configured name server that still exists. Its number is its
// place in the configuration, so that deleting one renames no other: the
// names are in records at the registrar.
type nameServer struct {
	Node
	number int
}

// servers are the configured name servers that still exist, in NS order.
func servers(c Config, nodes []Node) (out []nameServer) {
	for number, name := range c.NameServers {
		if i := slices.IndexFunc(nodes, func(n Node) bool { return n.Name == name }); i >= 0 {
			out = append(out, nameServer{nodes[i], number})
		}
	}
	return out
}

// Records hand the subdomain to the name servers.
func (m *Manager) Records(ctx context.Context) []Record {
	c := m.Config()
	out := []Record{}
	if c.Zone == "" {
		return out
	}
	var ns []Record
	for _, n := range servers(c, m.Nodes(ctx)) {
		out = append(out, Record{Name: Host(c.Zone, n.number), Type: "A", Value: n.IP.String()})
		ns = append(ns, Record{Name: c.Zone, Type: "NS", Value: Host(c.Zone, n.number)})
	}
	return append(out, ns...)
}

// Warnings are what would leave the subdomain unanswered too easily.
func (m *Manager) Warnings(ctx context.Context) []string {
	c := m.Config()
	out := []string{}
	if c.Zone == "" {
		return out
	}
	list := servers(c, m.Nodes(ctx))
	places := map[string]bool{}
	for _, n := range list {
		places[n.Region+"/"+n.Zone] = true
	}
	switch {
	case len(list) < 2:
		out = append(out, "There is one name server: while it is down, the subdomain is not answered. Add a second in another region.")
	case len(places) < 2:
		out = append(out, "The name servers are in the same region and zone: one outage can take them all. Put one elsewhere.")
	}
	return out
}

// Check is one result of asking from outside.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// Check asks public resolvers (lookup) whether the records are in place and
// the subdomain answers.
func (m *Manager) Check(ctx context.Context, lookup func(ctx context.Context, name, qtype string) []string) []Check {
	c := m.Config()
	out := []Check{}
	if c.Zone == "" {
		return out
	}
	var delegated []string
	for _, v := range lookup(ctx, c.Zone, "NS") {
		delegated = append(delegated, strings.ToLower(strings.TrimSuffix(v, ".")))
	}
	var missing []string
	for _, r := range m.Records(ctx) {
		switch r.Type {
		case "A":
			got := lookup(ctx, r.Name, "A")
			check := Check{Name: r.Name, OK: slices.Contains(got, r.Value), Detail: "answers " + r.Value}
			if !check.OK {
				check.Detail = "should be an A record with " + r.Value
				if len(got) > 0 {
					check.Detail += "; it answers " + strings.Join(got, ", ")
				}
			}
			out = append(out, check)
		case "NS":
			if !slices.Contains(delegated, r.Value) {
				missing = append(missing, r.Value)
			}
		}
	}
	check := Check{Name: "Delegation", OK: len(missing) == 0, Detail: c.Zone + " is handed to the name servers"}
	if !check.OK {
		check.Detail = "add NS records for " + c.Zone + ": " + strings.Join(missing, ", ")
	}
	out = append(out, check)
	answers := lookup(ctx, c.Zone, "A")
	check = Check{Name: "Answers", OK: len(answers) > 0, Detail: c.Zone + " answers " + strings.Join(answers, ", ")}
	if !check.OK {
		check.Detail = "no answer for " + c.Zone + ": the records may not have spread yet, or port 53 (UDP and TCP) is closed at the provider's firewall"
	}
	return append(out, check)
}

// locate places an address with the current table.
func (m *Manager) locate(ip netip.Addr) (geodns.Location, bool) {
	if m.Table == nil {
		return geodns.Location{}, false
	}
	raw, version := m.Table()
	m.mu.Lock()
	defer m.mu.Unlock()
	if version != m.version {
		m.version, m.table = version, nil
		if t, err := geodns.ParseTable(raw); err == nil {
			m.table = t
		} else if version != "" {
			m.log.Warn("global DNS: location table", "err", err)
		}
	}
	if m.table == nil {
		return geodns.Location{}, false
	}
	return m.table.Locate(ip)
}

// zones is what a name server answers, without what is its own.
func (m *Manager) zones(ctx context.Context, c Config, nodes []Node) *agentv1.DNSZones {
	zone := &agentv1.DNSZones_Zone{Name: c.Zone}
	for _, n := range servers(c, nodes) {
		zone.NameServers = append(zone.NameServers, &agentv1.DNSZones_NameServer{Host: Host(c.Zone, n.number), Address: n.IP.String()})
	}
	region := map[netip.Addr]string{}
	for _, n := range nodes {
		region[n.IP] = n.Region
	}
	for _, p := range m.Pools(ctx) {
		pool := &agentv1.DNSZones_Pool{Name: p.Name, Home: p.Home}
		for _, ip := range p.IPs {
			t := &agentv1.DNSZones_Target{Address: ip.String(), Region: region[ip]}
			if at, ok := m.locate(ip); ok {
				t.Lat, t.Lon = at.Lat, at.Lon
			}
			pool.Targets = append(pool.Targets, t)
		}
		zone.Pools = append(zone.Pools, pool)
	}
	out := &agentv1.DNSZones{Zones: []*agentv1.DNSZones_Zone{zone}, Serve: true}
	if m.Challenge != nil {
		out.ForwardZones, out.ForwardTo = m.Challenge()
	}
	return out
}

// record adds what one load balancer measured to its region.
func (m *Manager) record(ctx context.Context, nodeID string, r *agentv1.RttReport) {
	if !m.Enabled() {
		return
	}
	nodes := m.Nodes(ctx)
	i := slices.IndexFunc(nodes, func(n Node) bool { return n.ID == nodeID })
	if i < 0 || !nodes[i].IP.IsValid() {
		return
	}
	region := geodns.GroupOf(nodes[i].Region, nodes[i].IP)
	for _, a := range r.GetAreas() {
		// Only areas, never a single address.
		if area, err := netip.ParsePrefix(a.GetArea()); err == nil && area == geodns.Area(area.Addr()) {
			m.recorder.Add(region, area, a.GetMedianMs(), a.GetCount())
		}
	}
}

// measured is what the name servers should hold, worked out every
// timesEvery. Nothing measured: nil, and they keep what they have.
func (m *Manager) measured() *agentv1.MeasuredTimes {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.Now()
	if now.Sub(m.timesAt) < timesEvery {
		return m.times
	}
	all := m.recorder.Measured()
	if len(all) == 0 {
		return m.times
	}
	next := &agentv1.MeasuredTimes{}
	for _, v := range all {
		next.Times = append(next.Times, &agentv1.MeasuredTime{Area: v.Area.String(), Region: v.Region, Ms: v.Ms})
	}
	m.timesAt = now
	if !proto.Equal(next, m.times) {
		m.times = next
	}
	return m.times
}

// Reconcile sends each connected agent what changed for it.
func (m *Manager) Reconcile(ctx context.Context) {
	c := m.Config()
	if m.Apply != nil {
		m.Apply(c)
	}
	m.mu.Lock()
	connected := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		connected = append(connected, id)
	}
	m.mu.Unlock()
	if len(connected) == 0 {
		return
	}
	slices.Sort(connected)
	nodes := m.Nodes(ctx)
	var full *agentv1.DNSZones
	if c.Zone != "" {
		full = m.zones(ctx, c, nodes)
	}
	var table []byte
	version := ""
	if m.Table != nil {
		table, version = m.Table()
	}
	times := m.measured()
	for _, id := range connected {
		want := &agentv1.DNSZones{}
		i := slices.IndexFunc(nodes, func(n Node) bool { return n.ID == id })
		serves := full != nil && i >= 0 && slices.Contains(c.NameServers, nodes[i].Name)
		if serves {
			want = proto.Clone(full).(*agentv1.DNSZones)
			want.SelfAddress = nodes[i].IP.String()
		}
		m.mu.Lock()
		s := m.sessions[id]
		var sent *agentv1.DNSZones
		var timesSent *agentv1.MeasuredTimes
		tableSent := ""
		if s != nil {
			sent, tableSent, timesSent = s.sent, s.table, s.times
		}
		m.mu.Unlock()
		if s == nil {
			continue
		}
		if serves && version != "" && tableSent != version {
			if m.sendTable(id, version, table) {
				tableSent = version
			}
		}
		if serves && times != nil && timesSent != times {
			if m.Send(id, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_MeasuredTimes{MeasuredTimes: times}}) == nil {
				timesSent = times
			}
		}
		if !proto.Equal(sent, want) {
			if err := m.Send(id, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_DnsZones{DnsZones: want}}); err == nil {
				sent = want
			}
		}
		m.mu.Lock()
		if m.sessions[id] == s { // not reconnected meanwhile
			s.sent, s.table, s.times = sent, tableSent, timesSent
		}
		m.mu.Unlock()
	}
}

func (m *Manager) sendTable(node, version string, table []byte) bool {
	parts := (len(table) + tablePart - 1) / tablePart
	for i := range parts {
		msg := &agentv1.GeoTable{Version: version, Part: uint32(i), Parts: uint32(parts), Data: table[i*tablePart : min((i+1)*tablePart, len(table))]}
		if err := m.Send(node, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_GeoTable{GeoTable: msg}}); err != nil {
			return false
		}
	}
	return true
}

// Hooks notes which agents are connected and what they hold.
func (m *Manager) Hooks() agentgw.Hooks {
	return agentgw.Hooks{
		OnConnect: func(c agentgw.Conn) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if !slices.Contains(c.Hello.GetFeatures(), Feature) {
				delete(m.sessions, c.Node.ID)
				return
			}
			m.sessions[c.Node.ID] = &session{table: c.Hello.GetGeoVersion()}
			m.Kick()
		},
		OnRttReport: func(n store.Node, r *agentv1.RttReport) {
			m.record(context.Background(), n.ID, r)
		},
		OnDisconnect: func(n store.Node) {
			m.mu.Lock()
			defer m.mu.Unlock()
			delete(m.sessions, n.ID)
		},
	}
}

// Kick reconciles soon.
func (m *Manager) Kick() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// Run keeps the name servers supplied until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(every)
	defer t.Stop()
	m.Kick()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-m.kick:
		}
		m.Reconcile(ctx)
	}
}
