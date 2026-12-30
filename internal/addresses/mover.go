package addresses

// Floating IPs follow health (Phase 30c): an address a person linked to a
// load balancer is moved to a healthy server of it when its holder is down.

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/cloud"
	"github.com/ridoysheikh/syncloud/internal/lbhealth"
)

const (
	// moveEvery is the least time between two moves of one address: a
	// provider's network needs a moment, and flapping must not move it back
	// and forth.
	moveEvery = 5 * time.Minute
	// lookEvery is how long the provider's word about a healthy holder is
	// trusted.
	lookEvery = time.Minute
	moveRetry = 30 * time.Second
	// settle is waited after a start, until the balancers have been tested.
	settle = 30 * time.Second
)

// Floating is an address linked to a load balancer.
type Floating struct {
	ID, ProviderID, AddressID string
	IP                        netip.Addr
	Project                   string // whose load balancer ("" = the default)
	Configure                 bool   // the holder sets it on its interface
	Holder                    string // node ID ("" = unknown or nobody)
	MovedAt                   time.Time
}

// Node is a server of a load balancer.
type Node struct {
	ID, Name, ServerID string // ServerID: what the node's cloud calls it
	Ready              bool
	Main               netip.Addr // its own address, tested from outside
	IPs                []netip.Addr
}

// Links keeps the linked addresses.
type Links interface {
	Floating(ctx context.Context) ([]Floating, error)
	// Held records who holds an address; moved is zero unless it was moved.
	Held(ctx context.Context, id, node string, moved time.Time) error
}

// Problem is an address that could not be kept on a healthy server.
type Problem struct{ Name, Error string }

// Mover keeps every linked address on a healthy server.
type Mover struct {
	Links     Links
	Provider  func(ctx context.Context, providerID string) (cloud.AddressProvider, error)
	Balancers func(project string) []Node
	Now       func() time.Time
	// The provider load balancers whose targets are kept (balancers.go);
	// BalancerLinks nil means none. Nodes are all the cluster's nodes, and
	// TrustChanged runs when what may send the PROXY protocol changes.
	BalancerLinks    BalancerLinks
	BalancerProvider func(ctx context.Context, providerID string) (cloud.BalancerProvider, error)
	Nodes            func() []Node
	TrustChanged     func()
	// Changed runs when a holder changes: its agent has to set the address.
	Changed func()
	// Standby, while true, keeps everything as it is.
	Standby func() bool
	Log     *slog.Logger

	run sync.Mutex

	mu       sync.Mutex
	down     map[netip.Addr]bool
	problems map[string]string    // by linked address ID
	looked   map[string]time.Time // when the provider was last asked
	seen     map[string]bool      // the provider says the holder configures it
	healthy  map[string]string    // the healthy nodes a balancer was last given
	kick     chan struct{}
}

// SetHealth takes the newest decisions about the balancers; Run applies them.
func (m *Mover) SetHealth(states []lbhealth.State) {
	down := map[netip.Addr]bool{}
	for _, s := range states {
		if !s.Healthy {
			down[s.IP] = true
		}
	}
	m.mu.Lock()
	m.down = down
	m.mu.Unlock()
	m.Kick()
}

// Kick looks at the addresses soon, e.g. after one was linked.
func (m *Mover) Kick() {
	m.mu.Lock()
	kick := m.kicker()
	m.mu.Unlock()
	select {
	case kick <- struct{}{}:
	default:
	}
}

func (m *Mover) kicker() chan struct{} {
	if m.kick == nil {
		m.kick = make(chan struct{}, 1)
	}
	return m.kick
}

// Run applies health decisions and checks the holders until ctx ends.
func (m *Mover) Run(ctx context.Context) {
	m.mu.Lock()
	kick := m.kicker()
	m.mu.Unlock()
	select {
	case <-ctx.Done():
		return
	case <-time.After(settle):
	}
	t := time.NewTicker(moveRetry)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kick:
		}
		m.apply(ctx)
	}
}

// Sync applies the decisions now.
func (m *Mover) Sync(ctx context.Context, states []lbhealth.State) {
	m.SetHealth(states)
	m.apply(ctx)
}

func (m *Mover) apply(ctx context.Context) {
	if m.Standby != nil && m.Standby() {
		return
	}
	m.run.Lock()
	defer m.run.Unlock()
	links, err := m.Links.Floating(ctx)
	if err != nil {
		return
	}
	var balancers []ProviderBalancer
	if m.BalancerLinks != nil {
		if balancers, err = m.BalancerLinks.Balancers(ctx); err != nil {
			return
		}
	}
	keep := map[string]bool{}
	run := func(id, what, name string, do func(context.Context) error) {
		keep[id] = true
		one, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		msg := ""
		if err := do(one); err != nil {
			msg = err.Error()
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.problems == nil {
			m.problems = map[string]string{}
		}
		if msg != "" && m.problems[id] != msg && m.Log != nil {
			m.Log.Warn(what, "name", name, "error", msg)
		}
		m.problems[id] = msg
	}
	for _, f := range links {
		run(f.ID, "floating IP", f.IP.String(), func(ctx context.Context) error { return m.place(ctx, f) })
	}
	for _, b := range balancers {
		run(b.ID, "provider load balancer", b.label(), func(ctx context.Context) error { return m.keepTargets(ctx, b) })
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.problems {
		if !keep[id] {
			delete(m.problems, id)
		}
	}
}

// place makes sure one address sits on a healthy server.
func (m *Mover) place(ctx context.Context, f Floating) error {
	m.mu.Lock()
	down := m.down
	looked := m.looked[f.ID]
	m.mu.Unlock()
	group := m.Balancers(f.Project)
	// A holder is down when its own address does not answer; a server with
	// none of its own is judged by the floating one.
	holderDown := func(n Node) bool {
		if n.Main.IsValid() {
			return down[n.Main]
		}
		return down[f.IP]
	}
	unanswered := func() error {
		if down[f.IP] {
			return fmt.Errorf("it does not answer on its holder: check that the server has it set")
		}
		return nil
	}
	if i := slices.IndexFunc(group, func(n Node) bool { return n.ID == f.Holder }); i >= 0 && !holderDown(group[i]) && m.Now().Sub(looked) < lookEvery {
		return unanswered()
	}

	p, err := m.Provider(ctx, f.ProviderID)
	if err != nil {
		return err
	}
	list, err := p.Addresses(ctx)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(list, func(a cloud.MovableAddress) bool { return a.ID == f.AddressID })
	if at < 0 {
		return fmt.Errorf("the provider no longer has this address")
	}
	a := list[at]
	servers, err := p.Servers(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if m.looked == nil {
		m.looked, m.seen = map[string]time.Time{}, map[string]bool{}
	}
	m.looked[f.ID], m.seen[f.ID] = m.Now(), a.Configure
	m.mu.Unlock()

	var holder *Node
	for i := range group {
		if s := serverOf(group[i], servers); s != nil && s.ID == a.ServerID {
			holder = &group[i]
		}
	}
	held := ""
	if holder != nil {
		held = holder.ID
	}
	record := func(node string, moved time.Time) error {
		if err := m.Links.Held(ctx, f.ID, node, moved); err != nil {
			return err
		}
		if node != f.Holder && m.Changed != nil {
			m.Changed()
		}
		return nil
	}
	if holder != nil && !holderDown(*holder) {
		if err := record(held, time.Time{}); err != nil {
			return err
		}
		return unanswered()
	}
	if m.Now().Sub(f.MovedAt) < moveEvery {
		return record(held, time.Time{})
	}

	order := slices.Clone(group)
	sort.Slice(order, func(i, j int) bool { return order[i].Name < order[j].Name })
	for _, n := range order {
		s := serverOf(n, servers)
		if !n.Ready || n.Main.IsValid() && down[n.Main] || s == nil || s.Scope != a.Scope || s.ID == a.ServerID {
			continue
		}
		if err := p.Move(ctx, a.ID, s.ID); err != nil {
			return fmt.Errorf("move to %s: %w", n.Name, err)
		}
		if m.Log != nil {
			m.Log.Info("floating IP moved", "address", f.IP, "to", n.Name)
		}
		return record(n.ID, m.Now())
	}
	if err := record(held, time.Time{}); err != nil {
		return err
	}
	return fmt.Errorf("no healthy load balancer in %s can take it", a.Scope)
}

// serverOf finds a node's server at the provider: by the ID the node reports,
// by one of its addresses, else by name.
func serverOf(n Node, servers []cloud.CloudServer) *cloud.CloudServer {
	match := []func(cloud.CloudServer) bool{
		func(s cloud.CloudServer) bool { return n.ServerID != "" && s.ID == n.ServerID },
		func(s cloud.CloudServer) bool {
			return slices.ContainsFunc(s.IPs, func(ip netip.Addr) bool { return slices.Contains(n.IPs, ip) })
		},
		func(s cloud.CloudServer) bool { return strings.EqualFold(s.Name, n.Name) },
	}
	for _, f := range match {
		if i := slices.IndexFunc(servers, f); i >= 0 {
			return &servers[i]
		}
	}
	return nil
}

// Holders are the addresses each node has to set on its interface.
func (m *Mover) Holders(ctx context.Context) map[string][]netip.Addr {
	links, err := m.Links.Floating(ctx)
	if err != nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string][]netip.Addr{}
	for _, f := range links {
		if f.Holder != "" && (f.Configure || m.seen[f.ID]) {
			out[f.Holder] = append(out[f.Holder], f.IP)
		}
	}
	return out
}

// Problems are the addresses and load balancers that could not be kept right.
func (m *Mover) Problems() []Problem {
	links, err := m.Links.Floating(context.Background())
	if err != nil {
		return nil
	}
	var balancers []ProviderBalancer
	if m.BalancerLinks != nil {
		balancers, _ = m.BalancerLinks.Balancers(context.Background())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Problem
	for _, f := range links {
		if msg := m.problems[f.ID]; msg != "" {
			out = append(out, Problem{Name: f.IP.String(), Error: msg})
		}
	}
	for _, b := range balancers {
		if msg := m.problems[b.ID]; msg != "" {
			out = append(out, Problem{Name: b.label(), Error: msg})
		}
	}
	return out
}
