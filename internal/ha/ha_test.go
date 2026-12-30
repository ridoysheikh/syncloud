package ha

import (
	"context"
	"io"
	"log/slog"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/raft"
)

const testTimeout = 200 * time.Millisecond

// sim is a set of controllers on a network that can be split.
type sim struct {
	t       *testing.T
	peers   []Peer
	mu      sync.Mutex
	nodes   map[string]*simNode
	group   map[string]int // nodes in different groups cannot reach each other
	leading map[string]bool
	events  []string // "lead ID" and "lost ID", in order
	double  string
	epochs  []uint64
}

type simNode struct {
	node      *Node
	transport *raft.InmemTransport
	dir       string
	status    Status
	takeover  bool // a person ordered it to lead
	stop      context.CancelFunc
}

func newSim(t *testing.T, roles map[string]Role) *sim {
	t.Helper()
	s := &sim{t: t, nodes: map[string]*simNode{}, group: map[string]int{}, leading: map[string]bool{}}
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		if role, ok := roles[id]; ok {
			s.peers = append(s.peers, Peer{ID: id, Addr: id, Role: role})
			s.nodes[id] = &simNode{dir: t.TempDir(), status: Status{Complete: role == Standby}}
		}
	}
	t.Cleanup(func() {
		for id := range s.nodes {
			s.halt(id)
		}
	})
	return s
}

// start starts a node; it stands for the process being (re)started.
func (s *sim) start(id string) {
	s.t.Helper()
	s.mu.Lock()
	n := s.nodes[id]
	_, transport := raft.NewInmemTransport(raft.ServerAddress(id))
	n.transport = transport
	s.wire()
	var role Role
	for _, p := range s.peers {
		if p.ID == id {
			role = p.Role
		}
	}
	s.mu.Unlock()

	ctx, stop := context.WithCancel(context.Background())
	node, err := Start(ctx, Config{
		ID: id, Witness: role == Witness, Peers: s.peers, Dir: n.dir, Bootstrap: id == "a", Takeover: n.takeover,
		Transport: transport, Timeout: testTimeout, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Status: func() Status {
			s.mu.Lock()
			defer s.mu.Unlock()
			return n.status
		},
		Query: func(_ context.Context, p Peer) (Status, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if other := s.nodes[p.ID]; other.node != nil && s.group[id] == s.group[p.ID] {
				return other.status, nil
			}
			return Status{}, context.DeadlineExceeded
		},
	})
	if err != nil {
		s.t.Fatal(err)
	}
	s.mu.Lock()
	n.node, n.stop = node, stop
	s.mu.Unlock()

	go func() {
		select {
		case epoch := <-node.Lead():
			s.mu.Lock()
			for other, on := range s.leading {
				if on && other != id && s.stillLeads(other) {
					s.double = id + " led while " + other + " still did"
				}
			}
			s.leading[id] = true
			s.events = append(s.events, "lead "+id)
			s.epochs = append(s.epochs, epoch)
			n.status.Epoch = epoch // it writes the epoch into its database
			s.mu.Unlock()
		case <-ctx.Done():
			return
		}
		select {
		case <-node.Lost():
			s.mu.Lock()
			s.leading[id] = false
			s.events = append(s.events, "lost "+id)
			s.mu.Unlock()
		case <-ctx.Done():
		}
	}()
}

func (s *sim) startAll() {
	for _, p := range s.peers {
		s.start(p.ID)
	}
}

func (s *sim) halt(id string) {
	s.mu.Lock()
	n := s.nodes[id]
	node, stop := n.node, n.stop
	n.node, n.stop = nil, nil
	s.mu.Unlock()
	if node == nil {
		return
	}
	stop()
	node.Stop()
	s.mu.Lock()
	s.leading[id] = false
	s.mu.Unlock()
}

// stillLeads reports whether id leads at this moment. The events are recorded
// by goroutines that may run late: a node that is being halted (no node) or
// has already lost does not. s.mu is held.
func (s *sim) stillLeads(id string) bool {
	node := s.nodes[id].node
	if node == nil {
		return false
	}
	select {
	case <-node.Lost():
		return false
	default:
		return true
	}
}

// restartLost starts again the processes that ended by losing leadership.
func (s *sim) restartLost() {
	for id, n := range s.nodes {
		s.mu.Lock()
		node := n.node
		s.mu.Unlock()
		if node == nil {
			continue
		}
		select {
		case <-node.Lost():
			s.halt(id)
			s.start(id)
		default:
		}
	}
}

// wire connects the transports of nodes in the same group. s.mu is held.
func (s *sim) wire() {
	for id, n := range s.nodes {
		if n.transport == nil {
			continue
		}
		for other, m := range s.nodes {
			if other == id || m.transport == nil {
				continue
			}
			if s.group[id] == s.group[other] {
				n.transport.Connect(raft.ServerAddress(other), m.transport)
			} else {
				n.transport.Disconnect(raft.ServerAddress(other))
			}
		}
	}
}

func (s *sim) split(groups map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.group = groups
	s.wire()
}

func (s *sim) leader() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, on := range s.leading {
		if on {
			return id
		}
	}
	return ""
}

func (s *sim) until(what string, ok func() bool) {
	s.t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		s.restartLost()
		if time.Now().After(end) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.t.Fatalf("timed out waiting for %s; events: %v", what, s.events)
		}
	}
}

func (s *sim) check() {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.double != "" {
		s.t.Fatalf("two leaders: %s; events: %v", s.double, s.events)
	}
	for i := 1; i < len(s.epochs); i++ {
		if s.epochs[i] <= s.epochs[i-1] {
			s.t.Fatalf("epochs do not rise: %v", s.epochs)
		}
	}
}

func three() map[string]Role { return map[string]Role{"a": Standby, "b": Standby, "c": Standby} }

func TestOneLeaderAtATime(t *testing.T) {
	s := newSim(t, three())
	s.startAll()
	s.until("a first leader", func() bool { return s.leader() != "" })
	rnd := rand.New(rand.NewSource(20261229))
	for range 500 {
		switch rnd.Intn(4) {
		case 0:
			s.split(map[string]int{})
		case 1:
			s.split(map[string]int{[]string{"a", "b", "c"}[rnd.Intn(3)]: 1})
		case 2:
			s.split(map[string]int{"a": 1, "b": 2, "c": 3})
		}
		time.Sleep(time.Duration(rnd.Intn(80)) * time.Millisecond)
		s.restartLost()
		s.check()
	}
	s.split(map[string]int{})
	s.until("a leader after healing", func() bool { return s.leader() != "" })
	s.check()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.epochs) < 3 {
		t.Fatalf("only %d elections: the splits tested nothing", len(s.epochs))
	}
}

func TestIsolatedLeaderStopsBeforeTheNextStarts(t *testing.T) {
	s := newSim(t, three())
	s.startAll()
	s.until("a first leader", func() bool { return s.leader() != "" })
	old := s.leader()
	s.mu.Lock()
	s.events = nil
	s.mu.Unlock()
	s.split(map[string]int{old: 1})
	s.until("another leader", func() bool { l := s.leader(); return l != "" && l != old })
	s.check()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) < 2 || s.events[0] != "lost "+old {
		t.Fatalf("events = %v, want the old leader to stop first", s.events)
	}
}

func TestWitnessHandsOver(t *testing.T) {
	s := newSim(t, map[string]Role{"a": Standby, "b": Standby, "c": Witness})
	s.startAll()
	s.until("a first leader", func() bool { return s.leader() == "a" })
	s.mu.Lock()
	s.nodes["a"].status.Position = Position{Generation: 7, Offset: 100}
	s.nodes["b"].status = Status{Complete: true, Epoch: s.nodes["a"].status.Epoch, Position: Position{Generation: 7, Offset: 500}}
	node := s.nodes["a"].node
	s.mu.Unlock()
	if err := node.HandOver(context.Background(), "c"); err != nil {
		t.Fatal(err)
	}
	// The witness takes the vote and passes it to the newest copy.
	s.until("the newest standby to lead", func() bool { return s.leader() == "b" })
	s.check()
}

// A standby whose copy is incomplete never leads.
func TestIncompleteStandbyDoesNotLead(t *testing.T) {
	s := newSim(t, three())
	s.startAll()
	s.until("a first leader", func() bool { return s.leader() == "a" })
	s.mu.Lock()
	s.nodes["b"].status.Complete = false
	s.mu.Unlock()
	for range 5 {
		s.halt("a")
		s.until("c to lead", func() bool { return s.leader() == "c" })
		s.check()
		s.start("a")
		s.until("a to follow c", func() bool {
			s.mu.Lock()
			a := s.nodes["a"].node
			s.mu.Unlock()
			id, _, ok := a.Leader()
			return ok && id == "c"
		})
		s.mu.Lock()
		s.nodes["a"].status = s.nodes["c"].status // following, it has all of c's data
		node := s.nodes["c"].node
		s.mu.Unlock()
		if err := node.HandOver(context.Background(), "a"); err != nil {
			t.Fatal(err)
		}
		s.until("a to lead", func() bool { return s.leader() == "a" })
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.events {
		if e == "lead b" {
			t.Fatalf("an incomplete standby led: %v", s.events)
		}
	}
}

func TestTwoServersNeverElect(t *testing.T) {
	s := newSim(t, map[string]Role{"a": Standby, "b": Standby})
	s.startAll()
	s.until("the leader", func() bool { return s.leader() == "a" })
	s.halt("a")
	time.Sleep(10 * testTimeout)
	if l := s.leader(); l != "" {
		t.Fatalf("%s took over by itself", l)
	}
	s.start("a")
	s.until("the leader again", func() bool { return s.leader() == "a" })
	s.split(map[string]int{"b": 1})
	time.Sleep(10 * testTimeout)
	select {
	case <-s.nodes["a"].node.Lost():
		t.Fatal("the leader stopped because its standby is away")
	default:
	}
}

// A copy that fell behind does not lead by itself: it would replace the
// newer database of a leader that is only restarting.
func TestAnOldCopyWaitsForAPerson(t *testing.T) {
	s := newSim(t, map[string]Role{"a": Standby, "b": Standby, "c": Witness})
	s.nodes["b"].status = Status{Complete: true, Stale: true}
	s.startAll()
	s.until("a first leader", func() bool { return s.leader() == "a" })
	s.halt("a")
	for end := time.Now().Add(15 * testTimeout); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		s.restartLost()
		if l := s.leader(); l != "" {
			t.Fatalf("%s leads on an old copy", l)
		}
	}
	// The order to take over, which a restart picks up.
	s.halt("b")
	s.nodes["b"].takeover = true
	s.start("b")
	s.until("b leads on a person's order", func() bool { return s.leader() == "b" })
	s.check()
}

// The old leader, back again, leads rather than the copy that fell behind.
func TestTheNewerCopyWinsWhenItReturns(t *testing.T) {
	s := newSim(t, map[string]Role{"a": Standby, "b": Standby, "c": Witness})
	s.nodes["b"].status = Status{Complete: true, Stale: true}
	s.startAll()
	s.until("a first leader", func() bool { return s.leader() == "a" })
	s.halt("a")
	time.Sleep(5 * testTimeout)
	s.start("a")
	s.until("a again", func() bool { return s.leader() == "a" })
	s.check()
}

func TestNewerPrefersTheFreshCopy(t *testing.T) {
	fresh := Status{Epoch: 7, Position: Position{Generation: 1}}
	old := Status{Epoch: 7, Position: Position{Generation: 9}, Stale: true}
	if !newer(fresh, old) || newer(old, fresh) {
		t.Error("within one leader, a copy in step beats one that fell behind")
	}
	// A later leader's data is newer even if that copy then fell behind.
	if later := (Status{Epoch: 8, Stale: true}); !newer(later, fresh) {
		t.Error("the later leader's data ranks below an earlier one's")
	}
}
