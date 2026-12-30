package system

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/events"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// LocalNode is the controller's own node, which runs system tasks (§6.4).
const LocalNode = "ctl-0"

// TopicTask carries a TaskView whenever a system task changes.
const TopicTask = "system.task"

// resyncEvery re-sends every spec so drift (a container removed by hand,
// a spec change after upgrade) is corrected. Agents ignore unchanged specs.
const resyncEvery = time.Minute

type TaskView struct {
	TaskID      string     `json:"taskId"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Image       string     `json:"image"`
	Node        string     `json:"node"`
	State       string     `json:"state"` // pending, pulling, starting, running, exited, failed, removed
	Health      string     `json:"health"`
	Error       string     `json:"error"`
	ContainerID string     `json:"containerId"`
	StartedAt   *time.Time `json:"startedAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

type Manager struct {
	gw    *agentgw.Gateway
	bus   *events.Bus
	log   *slog.Logger
	specs []*agentv1.TaskSpec
	cfg   Config
	local string // Config.Node

	// Deliver sends a message to a node (tests; nil = the gateway).
	Deliver func(nodeID string, msg *agentv1.ConnectResponse) error

	mu     sync.Mutex
	nodeID string // ctl-0 when connected
	tasks  map[string]*TaskView
	peers  map[string]*peerState // other control servers, by node name
}

// peerState is what another control server's agent reported.
type peerState struct {
	id        string
	connected bool
	tasks     map[string]*agentv1.TaskStatus
}

func NewManager(gw *agentgw.Gateway, bus *events.Bus, log *slog.Logger, cfg Config) *Manager {
	m := &Manager{gw: gw, bus: bus, log: log, specs: Specs(cfg), cfg: cfg, local: cfg.Node, tasks: map[string]*TaskView{}, peers: map[string]*peerState{}}
	for _, c := range Components {
		m.tasks[c.TaskID] = &TaskView{TaskID: c.TaskID, Name: c.Name, Description: c.Description, Node: m.node(), State: "pending"}
	}
	for _, s := range m.specs {
		m.tasks[s.TaskId].Image = s.Image
	}
	return m
}

// node is where the system tasks run: the leading controller's server. It is
// set once, before any agent connects.
func (m *Manager) node() string {
	if m.local != "" {
		return m.local
	}
	return LocalNode
}

// Hooks returns the gateway hooks the manager needs.
func (m *Manager) Hooks() agentgw.Hooks {
	return agentgw.Hooks{OnConnect: m.onConnect, OnTaskStatus: m.onTaskStatus, OnDisconnect: m.onDisconnect}
}

func (m *Manager) onConnect(c agentgw.Conn) {
	node, snapshot := c.Node, c.Hello.GetTasks()
	if node.Name != m.node() {
		for _, id := range m.strays(node.Name, snapshot) {
			m.log.Info("removing a system task this server no longer runs", "node", node.Name, "task", id)
			m.stop(node.ID, id)
		}
		m.connectPeer(node, snapshot)
		return
	}
	m.mu.Lock()
	m.nodeID = node.ID
	m.mu.Unlock()

	wanted := map[string]bool{}
	for _, s := range m.currentSpecs() {
		wanted[s.TaskId] = true
	}
	for _, s := range snapshot {
		if wanted[s.TaskId] {
			m.onTaskStatus(node, s)
		} else if strings.HasPrefix(s.TaskId, TaskIDPrefix) {
			// A component dropped from this release: remove it.
			m.log.Info("removing obsolete system task", "task", s.TaskId)
			m.stop(node.ID, s.TaskId)
		}
	}
	m.applyAll(node.ID)
}

// connectPeer sends another control server the tasks it runs beside the
// leader.
func (m *Manager) connectPeer(node store.Node, snapshot []*agentv1.TaskStatus) {
	m.mu.Lock()
	if !slices.Contains(m.cfg.Peers, node.Name) {
		m.mu.Unlock()
		return
	}
	p := m.peers[node.Name]
	if p == nil {
		p = &peerState{}
		m.peers[node.Name] = p
	}
	p.id, p.connected, p.tasks = node.ID, true, map[string]*agentv1.TaskStatus{}
	for _, s := range snapshot {
		p.tasks[s.TaskId] = s
	}
	specs := PeerSpecs(m.cfg)
	m.mu.Unlock()
	m.apply(node.ID, specs)
}

func (m *Manager) onDisconnect(node store.Node) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.peers[node.Name]; p != nil {
		p.connected = false
	}
}

// Replica is a system task's copy on one control server.
type Replica struct {
	Node        string
	Connected   bool
	State       string
	ContainerID string
}

// Replicas lists a task on every control server that should run it, the
// leader first.
func (m *Manager) Replicas(id string) []Replica {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Replica
	if t := m.tasks[id]; t != nil {
		out = append(out, Replica{Node: m.node(), Connected: m.nodeID != "", State: t.State, ContainerID: t.ContainerID})
	}
	if !slices.ContainsFunc(PeerSpecs(m.cfg), func(s *agentv1.TaskSpec) bool { return s.TaskId == id }) {
		return out
	}
	for _, name := range m.cfg.Peers {
		r := Replica{Node: name, State: "pending"}
		if p := m.peers[name]; p != nil {
			r.Connected = p.connected
			if s := p.tasks[id]; s != nil {
				r.State, r.ContainerID = stateName(s.State), s.ContainerId
			}
		}
		out = append(out, r)
	}
	return out
}

// strays are the control plane's containers on a server that does not run
// them: they were left there before a takeover or a change of storage.
func (m *Manager) strays(node string, tasks []*agentv1.TaskStatus) []string {
	if node == m.node() {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	wanted := map[string]bool{}
	if slices.Contains(m.cfg.Peers, node) {
		for _, s := range PeerSpecs(m.cfg) {
			wanted[s.TaskId] = true
		}
	}
	var out []string
	for _, t := range tasks {
		if _, ok := m.tasks[t.GetTaskId()]; ok && !wanted[t.GetTaskId()] {
			out = append(out, t.GetTaskId())
		}
	}
	return out
}

func (m *Manager) onTaskStatus(node store.Node, s *agentv1.TaskStatus) {
	if node.Name != m.node() {
		m.mu.Lock()
		if p := m.peers[node.Name]; p != nil {
			p.tasks[s.TaskId] = s
		}
		m.mu.Unlock()
		return
	}
	m.mu.Lock()
	t, ok := m.tasks[s.TaskId]
	if !ok {
		m.mu.Unlock()
		return
	}
	t.State = stateName(s.State)
	t.Health = s.Health
	t.Error = s.Error
	t.ContainerID = s.ContainerId
	if s.Image != "" {
		t.Image = s.Image
	}
	t.StartedAt = nil
	if s.StartedAtUnix > 0 {
		at := time.Unix(s.StartedAtUnix, 0).UTC()
		t.StartedAt = &at
	}
	t.UpdatedAt = time.Now().UTC()
	v := *t
	m.mu.Unlock()
	m.bus.Publish(TopicTask, v)
}

// SetConfig re-renders the specs (e.g. after a base domain change) and applies
// them; agents recreate only the containers whose spec changed.
func (m *Manager) SetConfig(cfg Config) {
	m.mu.Lock()
	cfg.RegistryReadOnly = m.cfg.RegistryReadOnly // owned by SetRegistryReadOnly
	specs := Specs(cfg)
	was := map[string]bool{}
	for _, s := range m.specs {
		was[s.TaskId] = true
	}
	on := map[string]bool{}
	for _, s := range specs {
		on[s.TaskId] = true
		if t := m.tasks[s.TaskId]; t != nil {
			t.Image = s.Image
			if !was[s.TaskId] {
				t.State, t.Error = "pending", "" // just turned on
			}
		}
	}
	var off []string // components turned off: stop and remove them
	for _, s := range m.specs {
		if !on[s.TaskId] {
			off = append(off, s.TaskId)
			if t := m.tasks[s.TaskId]; t != nil {
				t.State = "removed"
			}
		}
	}
	var peerOff []string
	after := PeerSpecs(cfg)
	for _, s := range PeerSpecs(m.cfg) {
		if !slices.ContainsFunc(after, func(a *agentv1.TaskSpec) bool { return a.TaskId == s.TaskId }) {
			peerOff = append(peerOff, s.TaskId)
		}
	}
	m.cfg = cfg
	m.specs = specs
	id := m.nodeID
	peers := m.connectedPeers()
	m.mu.Unlock()
	if id != "" {
		for _, t := range off {
			m.stop(id, t)
		}
		m.applyAll(id)
	}
	for _, p := range peers {
		for _, t := range peerOff {
			m.stop(p, t)
		}
		m.apply(p, after)
	}
}

// connectedPeers are the other control servers' node IDs; m.mu is held.
func (m *Manager) connectedPeers() []string {
	var out []string
	for _, p := range m.peers {
		if p.connected {
			out = append(out, p.id)
		}
	}
	return out
}

// applyPeers re-sends the other control servers their tasks.
func (m *Manager) applyPeers() {
	m.mu.Lock()
	specs, peers := PeerSpecs(m.cfg), m.connectedPeers()
	m.mu.Unlock()
	for _, p := range peers {
		m.apply(p, specs)
	}
}

func (m *Manager) currentSpecs() []*agentv1.TaskSpec {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.specs
}

func (m *Manager) applyAll(nodeID string) { m.apply(nodeID, m.currentSpecs()) }

func (m *Manager) stop(nodeID, taskID string) {
	m.send(nodeID, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_StopTask{StopTask: &agentv1.StopTask{TaskId: taskID, TimeoutSeconds: 15, Remove: true}}})
}

func (m *Manager) apply(nodeID string, specs []*agentv1.TaskSpec) {
	for _, s := range specs {
		m.send(nodeID, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_RunTask{RunTask: &agentv1.RunTask{Spec: s}}})
	}
}

func (m *Manager) send(nodeID string, msg *agentv1.ConnectResponse) {
	deliver := m.Deliver
	if deliver == nil {
		deliver = m.gw.Send
	}
	if err := deliver(nodeID, msg); err != nil {
		m.log.Warn("send to node", "node", nodeID, "err", err)
	}
}

// Run periodically re-applies all system tasks until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(resyncEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.mu.Lock()
			id := m.nodeID
			m.mu.Unlock()
			if id != "" {
				m.applyAll(id)
			}
			m.applyPeers()
		}
	}
}

// List returns system tasks in manifest order.
func (m *Manager) List() []TaskView {
	m.mu.Lock()
	defer m.mu.Unlock()
	on := map[string]bool{}
	for _, s := range m.specs {
		on[s.TaskId] = true
	}
	out := make([]TaskView, 0, len(Components))
	for _, c := range Components {
		if on[c.TaskID] { // optional components that are off are not listed
			out = append(out, *m.tasks[c.TaskID])
		}
	}
	return out
}

func stateName(s agentv1.TaskState) string {
	switch s {
	case agentv1.TaskState_TASK_STATE_PULLING:
		return "pulling"
	case agentv1.TaskState_TASK_STATE_STARTING:
		return "starting"
	case agentv1.TaskState_TASK_STATE_RUNNING:
		return "running"
	case agentv1.TaskState_TASK_STATE_EXITED:
		return "exited"
	case agentv1.TaskState_TASK_STATE_FAILED:
		return "failed"
	case agentv1.TaskState_TASK_STATE_REMOVED:
		return "removed"
	}
	return "pending"
}

// SetRegistryReadOnly switches the registry in or out of read-only
// maintenance mode (the container is recreated).
func (m *Manager) SetRegistryReadOnly(ro bool) {
	m.mu.Lock()
	m.cfg.RegistryReadOnly = ro
	m.specs = Specs(m.cfg)
	id := m.nodeID
	m.mu.Unlock()
	if id != "" {
		m.applyAll(id)
	}
	m.applyPeers()
}

// NodeID is the controller node's ID ("" until it connects).
func (m *Manager) NodeID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nodeID
}

// Task returns one system task's current view.
func (m *Manager) Task(id string) (TaskView, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return TaskView{}, false
	}
	return *t, true
}
