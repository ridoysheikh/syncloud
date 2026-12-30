// Package ha decides which controller leads.
//
// A majority of the voters (the controllers and witnesses) elects the leader.
// A leader that loses the majority stops before the others may vote, and each
// leader has a higher epoch than the one before, which agents enforce. With
// fewer than three voters there is no election: neither of two servers can
// tell the other's death from a broken cable.
package ha

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/raft"
)

type Role string

const (
	Standby Role = "standby" // holds a copy and can lead
	Witness Role = "witness" // only votes
)

// Peer is one voter.
type Peer struct {
	ID, Addr string
	Role     Role
}

// Position is a place in the leader's log (replica.Position).
type Position struct {
	Generation uint64
	Offset     int64
}

// Status is what a standby's copy of the state is worth.
type Status struct {
	// Epoch is that of the leader the data comes from.
	Epoch    uint64
	Position Position
	// Complete says there is a whole copy to start from.
	Complete bool
	// Stale says the copy has not been in step with its leader for a while:
	// it leads only on a person's order.
	Stale bool `json:",omitempty"`
	// Leading says this controller leads now.
	Leading bool
}

// newer compares two copies: positions only compare within one leader.
func newer(a, b Status) bool {
	switch {
	case a.Epoch != b.Epoch:
		return a.Epoch > b.Epoch
	case a.Stale != b.Stale:
		return !a.Stale
	case a.Position.Generation != b.Position.Generation:
		return a.Position.Generation > b.Position.Generation
	}
	return a.Position.Offset > b.Position.Offset
}

type Config struct {
	ID      string
	Witness bool
	// Peers are all voters, this one included.
	Peers []Peer
	Dir   string
	// Bootstrap marks the controller that leads when the voters are first
	// set up, and always while there are fewer than three.
	Bootstrap bool
	// Takeover is the person's order to lead instead of a lost controller
	// (fewer than three voters).
	Takeover bool
	// Status is this controller's own copy (not used by a witness).
	Status func() Status
	// Query asks a standby for its Status.
	Query     func(context.Context, Peer) (Status, error)
	Transport raft.Transport
	// Timeout is raft's election timeout; 5 s allows for continents apart.
	Timeout time.Duration
	Log     *slog.Logger
}

// Node is this server's part in the election.
type Node struct {
	cfg  Config
	raft *raft.Raft // nil with fewer than three voters

	lead chan uint64
	lost chan struct{}
	stop context.CancelFunc
	done chan struct{}

	mu       sync.Mutex
	replaced bool // another controller took over (fewer than three voters)
	leading  bool
	ended    bool // leadership was lost: this process never leads again
	epoch    uint64
}

func Start(ctx context.Context, c Config) (*Node, error) {
	if c.Timeout <= 0 {
		c.Timeout = 5 * time.Second
	}
	ctx, stop := context.WithCancel(ctx)
	n := &Node{cfg: c, stop: stop, lead: make(chan uint64, 1), lost: make(chan struct{}), done: make(chan struct{})}
	if len(c.Peers) < 3 {
		if (c.Bootstrap || c.Takeover) && !c.Witness {
			n.startAlone(ctx)
		}
		close(n.done)
		return n, nil
	}

	st, err := openStore(c.Dir)
	if err != nil {
		stop()
		return nil, err
	}
	logger := quiet(c.Log)
	snaps, err := raft.NewFileSnapshotStoreWithLogger(c.Dir, 2, logger)
	if err != nil {
		stop()
		return nil, err
	}
	notify := make(chan bool, 64)
	rc := raft.DefaultConfig()
	rc.LocalID = raft.ServerID(c.ID)
	rc.HeartbeatTimeout, rc.ElectionTimeout = c.Timeout, c.Timeout
	// The leader gives up before anyone else may stand.
	rc.LeaderLeaseTimeout = c.Timeout * 4 / 5
	rc.NotifyCh = notify
	rc.Logger = logger
	existing, err := raft.HasExistingState(st, st, snaps)
	if err != nil {
		stop()
		return nil, err
	}
	n.raft, err = raft.NewRaft(rc, noState{}, st, st, snaps, c.Transport)
	if err != nil {
		stop()
		return nil, err
	}
	if c.Bootstrap && !existing {
		var servers []raft.Server
		for _, p := range c.Peers {
			servers = append(servers, raft.Server{ID: raft.ServerID(p.ID), Address: raft.ServerAddress(p.Addr)})
		}
		if err := n.raft.BootstrapCluster(raft.Configuration{Servers: servers}).Error(); err != nil {
			n.raft.Shutdown()
			stop()
			return nil, err
		}
	}
	go n.run(ctx, notify)
	return n, nil
}

// Lead receives the epoch when this controller becomes the leader.
func (n *Node) Lead() <-chan uint64 { return n.lead }

// Lost is closed when leadership is gone: the process must end at once.
func (n *Node) Lost() <-chan struct{} { return n.lost }

// Leader is who leads, as far as this node knows.
func (n *Node) Leader() (id string, epoch uint64, ok bool) {
	n.mu.Lock()
	leading, own := n.leading, n.epoch
	n.mu.Unlock()
	if leading {
		return n.cfg.ID, own, true
	}
	if n.raft == nil {
		return "", 0, false
	}
	_, lid := n.raft.LeaderWithID()
	if lid == "" || n.peer(string(lid)).Role == Witness {
		return "", 0, false
	}
	if !n.cfg.Witness {
		epoch = n.cfg.Status().Epoch
	}
	return string(lid), epoch, true
}

// HandOver passes leadership to another voter. Lost is closed once it is gone.
func (n *Node) HandOver(ctx context.Context, to string) error {
	if n.raft == nil {
		return errors.New("there is no election to hand over in: take over on the other controller")
	}
	p := n.peer(to)
	if p.ID == "" {
		return errors.New("no such controller: " + to)
	}
	return n.raft.LeadershipTransferToServer(raft.ServerID(p.ID), raft.ServerAddress(p.Addr)).Error()
}

// Replaced says another controller has taken over (fewer than three voters).
func (n *Node) Replaced() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.replaced
}

// Stop leaves the election.
func (n *Node) Stop() {
	n.stop()
	<-n.done
	if n.raft != nil {
		_ = n.raft.Shutdown().Error()
	}
}

func (n *Node) peer(id string) Peer {
	for _, p := range n.cfg.Peers {
		if p.ID == id {
			return p
		}
	}
	return Peer{}
}

func (n *Node) state() (leading, ended bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.leading, n.ended
}

// startAlone leads without an election: the only controller, or one of two.
// A restart is the same leadership and keeps its epoch, so that a standby
// that took over meanwhile stays ahead. Taking over raises it.
func (n *Node) startAlone(ctx context.Context) {
	own := n.cfg.Status().Epoch
	_, seen := n.best(ctx)
	switch {
	case n.cfg.Takeover:
		n.become(next(max(own, seen)))
	case n.ledElsewhere(ctx, own):
		n.mu.Lock()
		n.replaced = true
		n.mu.Unlock()
	case own == 0:
		n.become(next(seen))
	default:
		n.become(own)
	}
}

// ledElsewhere reports whether another controller leads with a newer epoch.
func (n *Node) ledElsewhere(ctx context.Context, own uint64) bool {
	ctx, cancel := context.WithTimeout(ctx, n.cfg.Timeout/2)
	defer cancel()
	for _, p := range n.cfg.Peers {
		if p.ID == n.cfg.ID || n.cfg.Query == nil {
			continue
		}
		if st, err := n.cfg.Query(ctx, p); err == nil && st.Leading && st.Epoch > own {
			return true
		}
	}
	return false
}

// next is above every epoch seen, and above any from before a restore.
func next(known uint64) uint64 { return max(known+1, uint64(time.Now().UnixMilli())) }

func (n *Node) become(epoch uint64) {
	n.mu.Lock()
	n.leading, n.epoch = true, epoch
	n.mu.Unlock()
	n.lead <- epoch
}

func (n *Node) lose() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.leading {
		return
	}
	n.leading, n.ended = false, true
	close(n.lost)
}

func (n *Node) run(ctx context.Context, notify <-chan bool) {
	defer close(n.done)
	tick := time.NewTicker(n.cfg.Timeout / 10)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case leads := <-notify:
			if !leads {
				n.lose()
				continue
			}
		case <-tick.C:
		}
		leading, _ := n.state()
		switch isRaftLeader := n.raft.State() == raft.Leader; {
		case leading && !isRaftLeader:
			n.lose()
		case !leading && isRaftLeader:
			n.elected(ctx)
		}
	}
}

// elected runs when the vote went to this node: it leads, or passes the vote
// to a controller that should.
func (n *Node) elected(ctx context.Context) {
	other, epoch := n.best(ctx)
	_, ended := n.state()
	if n.cfg.Witness || ended {
		n.pass(other)
		return
	}
	mine := n.cfg.Status()
	if other.ID != "" && (!mine.Complete || newer(other.status, mine)) {
		n.pass(other)
		return
	}
	if !mine.Complete || n.raft.VerifyLeader().Error() != nil {
		return
	}
	// Changes may be missing here that the last leader has: wait for it, or
	// for somebody to say that leading is worth losing them.
	if mine.Stale && !n.cfg.Takeover {
		return
	}
	n.become(next(max(epoch, mine.Epoch)))
}

func (n *Node) pass(to candidate) {
	if to.ID == "" {
		return // nobody can lead yet; asked again at the next tick
	}
	if err := n.raft.LeadershipTransferToServer(raft.ServerID(to.ID), raft.ServerAddress(to.Addr)).Error(); err != nil {
		n.cfg.Log.Debug("ha: hand the vote on", "to", to.ID, "err", err)
	}
}

type candidate struct {
	Peer
	status Status
}

// best asks the other standbys and returns the one with the newest complete
// copy (none: a zero candidate), and the highest epoch any of them knows.
func (n *Node) best(ctx context.Context) (candidate, uint64) {
	ctx, cancel := context.WithTimeout(ctx, n.cfg.Timeout/2)
	defer cancel()
	answers := make(chan candidate)
	asked := 0
	for _, p := range n.cfg.Peers {
		if p.ID == n.cfg.ID || p.Role != Standby || n.cfg.Query == nil {
			continue
		}
		asked++
		go func() {
			st, err := n.cfg.Query(ctx, p)
			if err != nil {
				p = Peer{}
			}
			answers <- candidate{p, st}
		}()
	}
	var out candidate
	var epoch uint64
	for range asked {
		c := <-answers
		epoch = max(epoch, c.status.Epoch)
		if c.ID != "" && c.status.Complete && (out.ID == "" || newer(c.status, out.status)) {
			out = c
		}
	}
	return out, epoch
}

// quiet is raft's logger: its warnings go to the controller's debug log.
func quiet(log *slog.Logger) hclog.Logger {
	return hclog.New(&hclog.LoggerOptions{Name: "raft", Level: hclog.Warn, Output: logWriter{log}})
}

// logWriter passes raft's own warnings to the controller's log.
type logWriter struct{ log *slog.Logger }

var _ io.Writer = logWriter{}

func (w logWriter) Write(p []byte) (int, error) {
	w.log.Debug(strings.TrimSpace(string(p)))
	return len(p), nil
}
