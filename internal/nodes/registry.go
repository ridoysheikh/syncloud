// Package nodes tracks live node state (§5.6). Heartbeats and metrics stay in
// memory; only status transitions are written to SQLite (D5).
package nodes

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/topology"
)

// Thresholds from §5.6.
const (
	HeartbeatInterval = 5 * time.Second
	SuspectAfter      = 20 * time.Second
	NotReadyAfter     = 60 * time.Second
	checkEvery        = 2 * time.Second
)

// TopicNode carries a View on every status change and heartbeat.
const TopicNode = "node.updated"

type Info struct {
	Hostname      string `json:"hostname"`
	OS            string `json:"os"`
	Kernel        string `json:"kernel"`
	Arch          string `json:"arch"`
	CPUCores      int    `json:"cpuCores"`
	MemoryBytes   uint64 `json:"memoryBytes"`
	DiskBytes     uint64 `json:"diskBytes"`
	DockerVersion string `json:"dockerVersion"`
	AgentVersion  string `json:"agentVersion"`
	// Where the provider's metadata says the server is ("" when unknown).
	Region   string `json:"detectedRegion,omitempty"`
	Zone     string `json:"detectedZone,omitempty"`
	Provider string `json:"provider,omitempty"`
	// Addresses are the public addresses on its interfaces (Phase 30c).
	Addresses []string `json:"addresses,omitempty"`
}

type Metrics struct {
	CPUPercent       float64 `json:"cpuPercent"`
	MemoryUsedBytes  uint64  `json:"memoryUsedBytes"`
	MemoryTotalBytes uint64  `json:"memoryTotalBytes"`
	DiskUsedBytes    uint64  `json:"diskUsedBytes"`
	DiskTotalBytes   uint64  `json:"diskTotalBytes"`
	Load1            float64 `json:"load1"`
	Load5            float64 `json:"load5"`
	Load15           float64 `json:"load15"`
	NetRxBytes       uint64  `json:"netRxBytes"`
	NetTxBytes       uint64  `json:"netTxBytes"`
	UptimeSeconds    int64   `json:"uptimeSeconds"`
}

// View is a node as the API and dashboard see it.
type View struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	StatusAt   time.Time  `json:"statusAt"`
	Connected  bool       `json:"connected"`
	LastSeenAt *time.Time `json:"lastSeenAt"`
	CreatedAt  time.Time  `json:"createdAt"`
	Info       Info       `json:"info"`
	Metrics    *Metrics   `json:"metrics"`
	// Schedulable allows new tasks (§6.4: off for the controller by default).
	Schedulable bool `json:"schedulable"`
	// Draining moves the node's tasks to other nodes.
	Draining bool `json:"draining"`
	// PoolID is the node's pool ("" outside any pool, §6.5).
	PoolID           string `json:"poolId"`
	ScaleInProtected bool   `json:"scaleInProtected"`
	// Region and Zone are where the node is: set by hand, else its pool's
	// label, else what its provider says (package topology).
	Region string `json:"region"`
	Zone   string `json:"zone"`
	// PlaceByHand is what was set on the node itself.
	PlaceByHand topology.Place `json:"placeByHand"`
}

type live struct {
	view      View
	connected int // number of open streams (a reconnect can briefly overlap)

	silentAt  time.Time // when it stopped being Ready; zero while Ready
	held      bool      // silent with most others: its tasks are left alone
	released  bool      // was held, then confirmed gone
	goneSince time.Time // held, and unreachable from an online controller
}

type Registry struct {
	st  *store.Store
	bus *events.Bus
	log *slog.Logger
	now func() time.Time

	// LocalName, Online and Answers are set before Load. They decide what a
	// silent majority means (outage.go). A nil Online means "yes", a nil
	// Answers "no".
	LocalName string                         // the controller's own node
	Online    func(ctx context.Context) bool // the controller reaches the internet
	Answers   func(nodeID string) bool       // the node answered on the private network lately

	mu      sync.Mutex
	nodes   map[string]*live
	started time.Time // when Load ran: timeouts count from here at the earliest

	poolPlaces map[string]topology.Place // pool ID → its label

	outageSince  time.Time
	outageReason string
	online       bool      // the last answer of Online
	onlineAt     time.Time // when it was asked
}

func NewRegistry(st *store.Store, bus *events.Bus, log *slog.Logger) *Registry {
	return &Registry{st: st, bus: bus, log: log, now: time.Now, nodes: map[string]*live{}, poolPlaces: map[string]topology.Place{}}
}

// Load fills the registry from SQLite at startup. Every node starts
// disconnected; heartbeat timeouts then apply from each node's last-seen time,
// so nodes that don't reconnect go Suspect and then Not ready. The stored
// last-seen time is only written on transitions, and agents need a moment to
// reconnect, so timeouts count from the controller's start at the earliest:
// restarting the controller never reschedules tasks. Nodes that were silent
// before the restart count from their stored last-seen time, so an outage that
// was holding them holds them again at once.
func (r *Registry) Load(ctx context.Context) error {
	list, err := r.st.ListNodes(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.started = r.now()
	for _, n := range list {
		v := View{ID: n.ID, Name: n.Name, Status: n.Status, StatusAt: n.StatusAt.UTC(), LastSeenAt: n.LastSeenAt, CreatedAt: n.CreatedAt.UTC(), Schedulable: n.Schedulable, Draining: n.Draining,
			PoolID: n.PoolID, ScaleInProtected: n.ScaleInProtected, PlaceByHand: topology.Place{Region: n.Region, Zone: n.Zone}}
		_ = json.Unmarshal([]byte(n.Info), &v.Info)
		l := &live{view: v}
		r.locate(l)
		if (n.Status == store.NodeSuspect || n.Status == store.NodeNotReady) && n.LastSeenAt != nil {
			l.silentAt = *n.LastSeenAt
		}
		r.nodes[n.ID] = l
	}
	r.holdSilent(r.started)
	return nil
}

// Added registers a freshly joined node.
func (r *Registry) Added(n store.Node) {
	r.mu.Lock()
	v := View{ID: n.ID, Name: n.Name, Status: n.Status, StatusAt: n.StatusAt.UTC(), CreatedAt: n.CreatedAt.UTC(), Schedulable: n.Schedulable, Draining: n.Draining,
		PoolID: n.PoolID, ScaleInProtected: n.ScaleInProtected, PlaceByHand: topology.Place{Region: n.Region, Zone: n.Zone}}
	l := &live{view: v}
	r.locate(l)
	r.nodes[n.ID] = l
	r.mu.Unlock()
	r.bus.Publish(TopicNode, v)
}

func (r *Registry) Removed(id string) {
	r.mu.Lock()
	delete(r.nodes, id)
	r.mu.Unlock()
	r.bus.Publish("node.removed", map[string]string{"id": id})
}

// Connected records an agent stream opening with its Hello info.
func (r *Registry) Connected(ctx context.Context, id string, info Info) {
	if b, err := json.Marshal(info); err == nil {
		if err := r.st.UpdateNodeInfo(ctx, id, string(b)); err != nil {
			r.log.Warn("store node info", "node", id, "err", err)
		}
	}
	r.update(ctx, id, func(l *live) {
		l.connected++
		l.view.Info = info
		r.seen(l)
	})
}

func (r *Registry) Heartbeat(ctx context.Context, id string, m Metrics) {
	r.update(ctx, id, func(l *live) {
		l.view.Metrics = &m
		r.seen(l)
	})
}

func (r *Registry) Disconnected(ctx context.Context, id string) {
	r.update(ctx, id, func(l *live) {
		if l.connected > 0 {
			l.connected--
		}
	})
}

// seen marks a sign of life; a node that was not Ready becomes Ready.
func (r *Registry) seen(l *live) {
	now := r.now()
	l.view.LastSeenAt = &now
	l.silentAt, l.held, l.released, l.goneSince = time.Time{}, false, false, time.Time{}
	if l.view.Status != store.NodeReady {
		l.view.Status, l.view.StatusAt = store.NodeReady, now
	}
}

// update applies f, persists a status change if one happened, and publishes the new view.
func (r *Registry) update(ctx context.Context, id string, f func(*live)) {
	r.mu.Lock()
	l, ok := r.nodes[id]
	if !ok {
		r.mu.Unlock()
		return
	}
	before := l.view.Status
	f(l)
	r.locate(l)
	l.view.Connected = l.connected > 0
	v := l.view
	r.mu.Unlock()

	if v.Status != before {
		r.persistStatus(ctx, v)
	}
	r.bus.Publish(TopicNode, v)
}

func (r *Registry) persistStatus(ctx context.Context, v View) {
	seen := v.StatusAt
	if v.LastSeenAt != nil {
		seen = *v.LastSeenAt
	}
	if err := r.st.SetNodeStatus(ctx, v.ID, v.Status, v.StatusAt, seen); err != nil {
		r.log.Error("store node status", "node", v.ID, "err", err)
	}
	r.log.Info("node status", "node", v.Name, "status", v.Status)
}

// List returns all nodes sorted by name.
// SetSchedulable updates the live view after the store changed.
func (r *Registry) SetSchedulable(ctx context.Context, id string, on, draining bool) {
	r.update(ctx, id, func(l *live) { l.view.Schedulable, l.view.Draining = on, draining })
}

// SetPool records a node's pool membership.
func (r *Registry) SetPool(ctx context.Context, id, poolID string, protected bool) {
	r.update(ctx, id, func(l *live) { l.view.PoolID, l.view.ScaleInProtected = poolID, protected })
}

// locate works out where a node is. r.mu must be held.
func (r *Registry) locate(l *live) {
	p := topology.Effective(l.view.PlaceByHand, r.poolPlaces[l.view.PoolID],
		topology.Place{Region: l.view.Info.Region, Zone: l.view.Info.Zone})
	l.view.Region, l.view.Zone = p.Region, p.Zone
}

// SetPlace updates the live view after what was set by hand changed.
func (r *Registry) SetPlace(ctx context.Context, id string, p topology.Place) {
	r.update(ctx, id, func(l *live) { l.view.PlaceByHand = p })
}

// SetPoolPlace records a node pool's label; its nodes move with it.
func (r *Registry) SetPoolPlace(poolID string, p topology.Place) {
	r.mu.Lock()
	if r.poolPlaces[poolID] == p {
		r.mu.Unlock()
		return
	}
	r.poolPlaces[poolID] = p
	var moved []View
	for _, l := range r.nodes {
		if l.view.PoolID == poolID {
			r.locate(l)
			moved = append(moved, l.view)
		}
	}
	r.mu.Unlock()
	for _, v := range moved {
		r.bus.Publish(TopicNode, v)
	}
}

// Get returns one node's view.
func (r *Registry) Get(id string) (View, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.nodes[id]
	if !ok {
		return View{}, false
	}
	return l.view, true
}

func (r *Registry) List() []View {
	r.mu.Lock()
	out := make([]View, 0, len(r.nodes))
	for _, l := range r.nodes {
		out = append(out, l.view)
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Run applies the heartbeat timeouts until ctx ends.
func (r *Registry) Run(ctx context.Context) {
	t := time.NewTicker(checkEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.checkTimeouts(ctx)
		}
	}
}

func (r *Registry) checkTimeouts(ctx context.Context) {
	now := r.now()
	var changed []View
	r.mu.Lock()
	for _, l := range r.nodes {
		if l.view.LastSeenAt == nil { // pending: never connected
			continue
		}
		since := now.Sub(*l.view.LastSeenAt)
		if s := now.Sub(r.started); !r.started.IsZero() && s < since {
			since = s
		}
		next := l.view.Status
		switch {
		case since >= NotReadyAfter:
			next = store.NodeNotReady
		case since >= SuspectAfter:
			next = store.NodeSuspect
		}
		if next != l.view.Status {
			if l.view.Status == store.NodeReady {
				l.silentAt = now
			}
			l.view.Status, l.view.StatusAt = next, now
			changed = append(changed, l.view)
		}
	}
	r.holdSilent(now)
	r.mu.Unlock()
	for _, v := range changed {
		r.persistStatus(ctx, v)
		r.bus.Publish(TopicNode, v)
	}
	r.judge(ctx)
}
