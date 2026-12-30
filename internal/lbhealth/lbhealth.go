// Package lbhealth watches every load balancer from outside (Phase 30c):
// nodes in other places open TLS to each public address, and one decision,
// which addresses are healthy, drives DNS, floating IPs and provider load
// balancers.
package lbhealth

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sort"
	"sync"
	"time"
)

const (
	// Every is the time between two rounds of tests.
	Every = 5 * time.Second
	// downAfter failed rounds in a row take an address out; upAfter without
	// one brings it back.
	downAfter = 3
	upAfter   = 60 * time.Second
	// holdFor is how long the last decision stands when the measuring itself
	// is in doubt.
	holdFor = 2 * time.Minute
)

// ErrNoAnswer means the witness could not be asked: it has no vote.
var ErrNoAnswer = errors.New("the witness did not answer")

// Target is one public address of a load balancer.
type Target struct {
	IP     netip.Addr
	NodeID string // the node serving it, which is no witness of it
	Zone   string
	Name   string // the server name to ask for ("" = any)
}

// Witness is a connected node that can test an address.
type Witness struct{ ID, Zone string }

// State is the decision about one address.
type State struct {
	IP      netip.Addr `json:"ip"`
	Healthy bool       `json:"healthy"`
	Since   time.Time  `json:"since"`
	Error   string     `json:"error,omitempty"`
	Seen    []string   `json:"seen"` // the nodes that tested it
}

// Manager tests the targets and keeps the decisions.
type Manager struct {
	Targets   func() []Target
	Witnesses func() []Witness
	// Probe asks a witness to open TLS to the target.
	Probe func(ctx context.Context, witness string, t Target) error
	// Offline reports that the controller cannot trust what it sees.
	Offline func() bool
	Now     func() time.Time

	mu        sync.Mutex
	track     map[netip.Addr]*track
	published []State
	doubtFrom time.Time // since when the measuring has been in doubt
	subs      []func([]State)
}

// track is what the tests say about one address.
type track struct {
	failed     int // rounds in a row
	down       bool
	lastFailed time.Time
	err        string
	seen       []string
}

// Subscribe calls f whenever the decisions change.
func (m *Manager) Subscribe(f func([]State)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subs = append(m.subs, f)
}

// States returns the decisions, by address.
func (m *Manager) States() []State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.published)
}

// Run tests every Every until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Round(ctx)
		}
	}
}

type result struct {
	answered, failed bool
	err              string
	seen             []string
}

// Round tests every target once and publishes what follows from it.
func (m *Manager) Round(ctx context.Context) {
	targets, witnesses := m.Targets(), m.Witnesses()
	results := make([]result, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = m.test(ctx, t, witnesses)
		}()
	}
	wg.Wait()
	m.decide(targets, results)
}

// test asks two witnesses, from other zones where possible; when they
// disagree a third decides.
func (m *Manager) test(ctx context.Context, t Target, all []Witness) (r result) {
	var ws []Witness
	for _, w := range all {
		if w.ID != t.NodeID {
			ws = append(ws, w)
		}
	}
	sort.SliceStable(ws, func(i, j int) bool {
		if a, b := ws[i].Zone == t.Zone, ws[j].Zone == t.Zone; a != b {
			return b
		}
		return ws[i].ID < ws[j].ID
	})
	ok, bad := 0, 0
	ask := func(w Witness) {
		err := m.Probe(ctx, w.ID, t)
		if errors.Is(err, ErrNoAnswer) {
			return
		}
		r.seen = append(r.seen, w.ID)
		if err == nil {
			ok++
		} else {
			bad++
			r.err = err.Error()
		}
	}
	next := 0
	for ; next < len(ws) && ok+bad < 2; next++ {
		ask(ws[next])
	}
	for ; next < len(ws) && ok == bad && ok > 0; next++ {
		ask(ws[next])
	}
	r.answered = ok+bad > 0
	// One witness decides alone; of two that disagree with no third, the one
	// that got through is believed.
	r.failed = r.answered && bad > ok
	return r
}

func (m *Manager) decide(targets []Target, results []result) {
	now := m.Now()
	m.mu.Lock()
	if m.track == nil {
		m.track = map[netip.Addr]*track{}
	}
	keep := map[netip.Addr]bool{}
	// Servers, not addresses: one with a floating IP has two, and its death
	// is still one death.
	servers, failing := map[string]bool{}, map[string]bool{}
	for i, t := range targets {
		keep[t.IP] = true
		k := m.track[t.IP]
		if k == nil {
			k = &track{}
			m.track[t.IP] = k
		}
		r := results[i]
		server := t.NodeID
		if server == "" {
			server = t.IP.String() // an address nobody holds
		}
		servers[server] = true
		if r.failed || k.down {
			failing[server] = true
		}
		if !r.answered {
			continue
		}
		k.seen = r.seen
		if r.failed {
			k.failed++
			k.lastFailed, k.err = now, r.err
			if k.failed >= downAfter {
				k.down = true
			}
			continue
		}
		k.failed = 0
		if k.down && now.Sub(k.lastFailed) >= upAfter {
			k.down, k.err = false, ""
		}
	}
	for ip := range m.track {
		if !keep[ip] {
			delete(m.track, ip)
		}
	}

	// Most of them failing at once, or a controller that is cut off, says
	// more about the measuring than about the load balancers.
	doubt := len(failing)*2 > len(servers) && len(servers) > 1 || m.Offline != nil && m.Offline()
	switch {
	case !doubt:
		m.doubtFrom = time.Time{}
	case m.doubtFrom.IsZero():
		m.doubtFrom = now
	}
	held := doubt && now.Sub(m.doubtFrom) < holdFor

	before := map[netip.Addr]State{}
	for _, s := range m.published {
		before[s.IP] = s
	}
	next := make([]State, 0, len(targets))
	up := 0
	for _, t := range targets {
		k := m.track[t.IP]
		s, known := before[t.IP]
		if !known {
			s = State{IP: t.IP, Healthy: true, Since: now}
		}
		s.Seen, s.Error = k.seen, k.err
		if !held && s.Healthy == k.down {
			s.Healthy, s.Since = !k.down, now
		}
		if s.Healthy {
			up++
		}
		next = append(next, s)
	}
	// Never leave the outputs with nothing: the last decision stands.
	if up == 0 {
		for i := range next {
			if s, known := before[next[i].IP]; known {
				next[i].Healthy, next[i].Since = s.Healthy, s.Since
			} else {
				next[i].Healthy = true
			}
		}
	}
	sort.Slice(next, func(i, j int) bool { return next[i].IP.Less(next[j].IP) })
	changed := !slices.EqualFunc(m.published, next, func(a, b State) bool { return a.IP == b.IP && a.Healthy == b.Healthy })
	m.published = next
	subs := slices.Clone(m.subs)
	m.mu.Unlock()
	if changed {
		for _, f := range subs {
			f(slices.Clone(next))
		}
	}
}
