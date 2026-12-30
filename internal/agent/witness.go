package agent

import (
	"context"
	"log/slog"
	"reflect"
	"sync"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/ha"
)

// witness is this node's vote in the controller election (Phase 30d): a small
// part that holds no copy of the state and no secrets. The voter list is kept
// on disk, so it votes while there is no controller.
type witness struct {
	dir string
	log *slog.Logger

	mu        sync.Mutex
	list      ha.Cluster
	node      *ha.Node
	transport *ha.Transport

	retry time.Duration
	again *time.Timer // tries to listen again
}

func newWitness(dir string, log *slog.Logger) *witness {
	return &witness{dir: dir, log: log, retry: 5 * time.Second}
}

// clusterFrom reads the leader's message.
func clusterFrom(m *agentv1.Voters) ha.Cluster {
	var c ha.Cluster
	for _, v := range m.GetVoters() {
		c.Voters = append(c.Voters, ha.Voter{ID: v.GetId(), Addr: v.GetAddr(), Role: ha.Role(v.GetRole())})
	}
	return c
}

// load votes again after a restart of the agent.
func (w *witness) load(ctx context.Context) {
	c, err := ha.ReadCluster(w.dir)
	if err != nil {
		w.log.Warn("witness: read the voter list", "err", err)
	} else if c != nil {
		w.apply(ctx, *c)
	}
}

// apply takes the leader's voter list: this node votes while it is in it.
func (w *witness) apply(ctx context.Context, c ha.Cluster) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.applyLocked(ctx, c)
}

func (w *witness) applyLocked(ctx context.Context, c ha.Cluster) {
	id, err := ReadIdentity(w.dir)
	if err != nil {
		w.log.Warn("witness", "err", err)
		return
	}
	self, listed := c.Voter(id.NodeID)
	listed = listed && self.Role == ha.Witness
	if w.node != nil && listed && reflect.DeepEqual(c.Peers(), w.list.Peers()) {
		return
	}
	w.stop()
	w.list = c
	if !listed {
		c = ha.Cluster{}
	}
	if err := ha.WriteCluster(w.dir, c); err != nil {
		w.log.Warn("witness: keep the voter list", "err", err)
	}
	if !listed {
		return
	}
	transport, err := ha.Listen(ha.TransportConfig{
		ID: id.NodeID, Listen: self.Addr, Peers: c.Peers(), Membership: c.Membership(),
		Roots: id.Roots(), Cert: id.Certificate, Status: func() ha.Status { return ha.Status{} }, Log: w.log,
	})
	if err != nil {
		// The private network may not be up yet, and there may be no
		// leader to send the list again.
		w.log.Warn("witness: listen for the controllers", "addr", self.Addr, "err", err)
		var timer *time.Timer
		timer = time.AfterFunc(w.retry, func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.again == timer && ctx.Err() == nil {
				w.applyLocked(ctx, w.list)
			}
		})
		w.again = timer
		return
	}
	node, err := ha.Start(ctx, ha.Config{
		ID: id.NodeID, Witness: true, Peers: c.Peers(), Dir: c.Dir(w.dir),
		Transport: transport.Raft(), Query: transport.Query, Log: w.log,
	})
	if err != nil {
		transport.Close()
		w.log.Warn("witness: join the election", "err", err)
		return
	}
	w.node, w.transport = node, transport
	w.log.Info("witness: voting in the controller election", "voters", len(c.Voters))
}

func (w *witness) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stop()
}

// stop leaves the election. w.mu is held.
func (w *witness) stop() {
	if w.again != nil {
		w.again.Stop()
		w.again = nil
	}
	if w.node != nil {
		w.node.Stop()
		w.node = nil
	}
	if w.transport != nil {
		w.transport.Close()
		w.transport = nil
	}
}
