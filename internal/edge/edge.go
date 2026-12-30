// Package edge runs Traefik replicas on edge nodes (§8.5): nodes of edge
// pools serve public traffic with the routes and certificates the controller
// serves them over the private network, and keep serving with the last
// configuration when the controller is down.
package edge

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agent/edgecache"
	"github.com/ridoysheikh/syncloud/internal/agent/spechash"
	"github.com/ridoysheikh/syncloud/internal/agentgw"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/mesh"
	"github.com/ridoysheikh/syncloud/internal/metrics"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/traefik"
)

// TaskID is the edge Traefik's task ID on every edge node.
const TaskID = edgecache.TaskID

// AdminPort is Traefik's ping and metrics port on the node's mesh address.
const AdminPort = "8082"

// Config of the edge replicas.
type Config struct {
	Image        string
	TraefikToken string
	TokenHeader  string
	// ControllerURL is the controller's API on the private network.
	ControllerURL func() string
	// Edges lists the nodes that run a replica: those of edge pools and the
	// projects' own load balancers (D22).
	Edges func() []nodes.View
	// EdgePool reports nodes of edge pools (nil: all of Edges).
	EdgePool func(nodeID string) bool
	// Projects lists the projects a node is the load balancer of.
	Projects func(nodeName string) []string
	// Settings returns the global Traefik settings (§5.7).
	Settings func() traefik.Settings
	// DatabaseEntrypoints are the public database entrypoints (name -> address).
	DatabaseEntrypoints map[string]string
	// ServiceEntrypoints returns the public service ports' entrypoints
	// (Phase 15c; may be nil).
	ServiceEntrypoints func() map[string]string
}

// Health is the controller's view of one edge.
type Health struct {
	NodeID    string    `json:"nodeId"`
	Node      string    `json:"node"`
	MeshIP    string    `json:"meshIp"`
	Address   string    `json:"address"` // public (point DNS here)
	State     string    `json:"state"`   // healthy | unhealthy | starting
	Error     string    `json:"error,omitempty"`
	Container string    `json:"container"` // the Traefik task state on the node
	CheckedAt time.Time `json:"checkedAt"`
	// EdgePool: the node is in an edge pool and serves the default
	// ingress; Projects chose it as their load balancer.
	EdgePool bool     `json:"edgePool"`
	Projects []string `json:"projects"`
}

type Manager struct {
	st      *store.Store
	gw      *agentgw.Gateway
	metrics *metrics.Store
	names   metrics.ServiceNames
	cfg     Config
	log     *slog.Logger
	http    *http.Client

	mu     sync.Mutex
	health map[string]*Health
	state  map[string]string // node ID -> container state
	ports  map[string]bool   // nodes running the port proxy
	cached map[string]bool   // node names whose agent serves edgecache.Addr

	// A changed command restarts an edge's Traefik, so the serving edges are
	// changed one at a time (rollout.go).
	sent     map[string]hashes // what each node was last told to run
	running  map[string]hashes // what each node says is running
	answered map[string]bool   // whether each node's Traefik answered last
	rolling  string            // the node being changed

	send   func(nodeID string, msg *agentv1.ConnectResponse) error
	meshIP func(ctx context.Context, nodeID string) string
}

func New(st *store.Store, gw *agentgw.Gateway, ms *metrics.Store, names metrics.ServiceNames, cfg Config, log *slog.Logger) *Manager {
	m := &Manager{st: st, gw: gw, metrics: ms, names: names, cfg: cfg, log: log, http: &http.Client{Timeout: 3 * time.Second},
		health: map[string]*Health{}, state: map[string]string{}, ports: map[string]bool{}, cached: map[string]bool{},
		sent: map[string]hashes{}, running: map[string]hashes{}, answered: map[string]bool{}}
	m.meshIP = m.nodeMeshIP
	m.send = func(nodeID string, msg *agentv1.ConnectResponse) error { return m.gw.Send(nodeID, msg) }
	return m
}

func (m *Manager) isEdge(nodeID string) bool {
	for _, v := range m.cfg.Edges() {
		if v.ID == nodeID {
			return true
		}
	}
	return false
}

func (m *Manager) nodeMeshIP(ctx context.Context, nodeID string) string {
	nn, err := m.st.NodeNetwork(ctx, nodeID)
	if err != nil {
		return ""
	}
	return mesh.MeshAddr(nn.MeshIndex).String()
}

// configURL is where a node's Traefik reads its configuration: the agent's
// copy when it keeps one, else the controller.
func (m *Manager) configURL(nodeName string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cached[nodeName] {
		return "http://" + edgecache.Addr + "/internal/traefik/config"
	}
	return m.cfg.ControllerURL() + "/internal/traefik/config"
}

// Spec is the edge Traefik for one node.
func (m *Manager) Spec(nodeName, meshIP string) *agentv1.TaskSpec {
	return &agentv1.TaskSpec{
		TaskId: TaskID, Name: "syncloud-edge-traefik", Image: m.cfg.Image,
		Command: traefik.WithStatic(append([]string{
			"--global.checkNewVersion=false",
			"--global.sendAnonymousUsage=false",
			"--entrypoints.web.address=:80",
			"--entrypoints.websecure.address=:443",
			"--entrypoints.websecure.http.tls=true",
			"--entrypoints.admin.address=" + net.JoinHostPort(meshIP, AdminPort),
			"--ping=true",
			"--ping.entrypoint=admin",
			"--metrics.prometheus=true",
			"--metrics.prometheus.entrypoint=admin",
			"--metrics.prometheus.addRoutersLabels=true",
			"--metrics.prometheus.addServicesLabels=true",
			"--metrics.prometheus.buckets=0.002,0.005,0.01,0.025,0.05,0.1,0.25,0.5,1,2.5,5,10",
			"--providers.http.endpoint=" + m.configURL(nodeName) + "?edge=" + nodeName,
			"--providers.http.pollInterval=2s",
			fmt.Sprintf("--providers.http.headers.%s=%s", m.cfg.TokenHeader, m.cfg.TraefikToken),
			"--accesslog=true",
			"--accesslog.format=json",
		}, traefik.Entrypoints(m.cfg.DatabaseEntrypoints)...), m.settings()),
		NetworkMode: "host",
		System:      true,
	}
}

// PortsSpec is the node's Traefik for users' public ports (nil: none open).
func (m *Manager) PortsSpec(nodeName string) *agentv1.TaskSpec {
	if m.cfg.ServiceEntrypoints == nil {
		return nil
	}
	eps := m.cfg.ServiceEntrypoints()
	if len(eps) == 0 {
		return nil
	}
	return &agentv1.TaskSpec{
		TaskId: traefik.EdgePortsTaskID, Name: "syncloud-edge-ports", Image: m.cfg.Image,
		Command: traefik.PortsCommand(eps, m.configURL(nodeName)+"?ports=1&edge="+nodeName,
			m.cfg.TokenHeader, m.cfg.TraefikToken, m.settings()),
		NetworkMode: "host",
		System:      true,
	}
}

func (m *Manager) settings() traefik.Settings {
	if m.cfg.Settings == nil {
		return traefik.DefaultSettings()
	}
	return m.cfg.Settings()
}

// Healthy reports whether a node's replica answered its last check.
func (m *Manager) Healthy(node string) (healthy, known bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, h := range m.health {
		if h.Node == node {
			return h.State == "healthy", true
		}
	}
	return false, false
}

// Refresh re-sends the replica to every edge node (after a settings change).
func (m *Manager) Refresh(ctx context.Context) {
	for _, v := range m.cfg.Edges() {
		m.apply(ctx, v.ID, v.Name)
	}
}

// Hooks start the replica when an edge node connects and remove it from
// nodes that left their edge pool.
func (m *Manager) Hooks() agentgw.Hooks {
	return agentgw.Hooks{
		OnConnect: func(c agentgw.Conn) {
			m.hello(c)
			has := false
			for _, t := range c.Hello.GetTasks() {
				has = has || t.GetTaskId() == TaskID
				if t.GetTaskId() == traefik.EdgePortsTaskID {
					m.mu.Lock()
					m.ports[c.Node.ID] = true
					m.mu.Unlock()
				}
			}
			switch {
			case m.isEdge(c.Node.ID):
				m.apply(context.Background(), c.Node.ID, c.Node.Name)
			case has:
				m.stop(c.Node.ID)
			}
		},
		OnTaskStatus: func(node store.Node, s *agentv1.TaskStatus) {
			m.noteRunning(node.ID, s)
			if s.GetTaskId() != TaskID {
				return
			}
			m.mu.Lock()
			m.state[node.ID] = map[agentv1.TaskState]string{
				agentv1.TaskState_TASK_STATE_RUNNING: "running", agentv1.TaskState_TASK_STATE_STARTING: "starting",
				agentv1.TaskState_TASK_STATE_PULLING: "pulling", agentv1.TaskState_TASK_STATE_EXITED: "exited",
				agentv1.TaskState_TASK_STATE_FAILED: "failed", agentv1.TaskState_TASK_STATE_REMOVED: "removed",
			}[s.GetState()]
			m.mu.Unlock()
		},
	}
}

func (m *Manager) apply(ctx context.Context, nodeID, name string) {
	ip := m.meshIP(ctx, nodeID)
	if ip == "" {
		return // not on the private network yet
	}
	main, ports := m.Spec(name, ip), m.PortsSpec(name)
	h := hashes{main: spechash.Of(main)}
	if ports != nil {
		h.ports = spechash.Of(ports)
	}
	if !m.mayChange(nodeID, h) {
		return
	}
	if err := m.run(nodeID, main); err != nil {
		m.abandon(nodeID) // not connected: it holds nothing up
		return
	}
	m.mu.Lock()
	m.sent[nodeID] = h
	had := m.ports[nodeID]
	if ports != nil {
		m.ports[nodeID] = true
	} else {
		delete(m.ports, nodeID)
	}
	m.mu.Unlock()
	switch {
	case ports != nil:
		_ = m.run(nodeID, ports)
	case had:
		m.remove(nodeID, traefik.EdgePortsTaskID)
	}
}

func (m *Manager) run(nodeID string, s *agentv1.TaskSpec) error {
	return m.send(nodeID, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_RunTask{RunTask: &agentv1.RunTask{Spec: s}}})
}

func (m *Manager) remove(nodeID, taskID string) {
	_ = m.send(nodeID, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_StopTask{StopTask: &agentv1.StopTask{TaskId: taskID, TimeoutSeconds: 10, Remove: true}}})
}

func (m *Manager) stop(nodeID string) {
	m.remove(nodeID, TaskID)
	m.remove(nodeID, traefik.EdgePortsTaskID)
	m.mu.Lock()
	delete(m.ports, nodeID)
	delete(m.health, nodeID)
	delete(m.state, nodeID)
	delete(m.sent, nodeID)
	delete(m.running, nodeID)
	delete(m.answered, nodeID)
	if m.rolling == nodeID {
		m.rolling = ""
	}
	m.mu.Unlock()
}

// Run keeps replicas on every edge node, removes them from former edges,
// checks their health and imports their metrics, every 10 seconds.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	known := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		edges := m.cfg.Edges()
		now := map[string]bool{}
		addrs := map[string]string{}
		if nets, err := m.st.ListNodeNetworks(ctx); err == nil {
			for _, n := range nets {
				if h, _, err := net.SplitHostPort(n.Endpoint); err == nil {
					addrs[n.NodeID] = h
				}
			}
		}
		for _, v := range edges {
			now[v.ID] = true
			m.apply(ctx, v.ID, v.Name)
			ip := m.meshIP(ctx, v.ID)
			h := &Health{NodeID: v.ID, Node: v.Name, MeshIP: ip, Address: addrs[v.ID], CheckedAt: time.Now().UTC(), State: "healthy",
				EdgePool: m.cfg.EdgePool == nil || m.cfg.EdgePool(v.ID), Projects: []string{}}
			if m.cfg.Projects != nil {
				if ps := m.cfg.Projects(v.Name); ps != nil {
					h.Projects = ps
				}
			}
			m.mu.Lock()
			h.Container = m.state[v.ID]
			m.mu.Unlock()
			if err := m.ping(ctx, ip); err != nil {
				h.State, h.Error = "unhealthy", err.Error()
				if h.Container != "running" {
					h.State = "starting"
				}
			} else if m.metrics != nil {
				_ = m.metrics.ScrapeTraefikOnce(ctx, "http://"+net.JoinHostPort(ip, AdminPort)+"/metrics", v.Name, m.names)
			}
			m.settle(v.ID, h.State == "healthy")
			m.mu.Lock()
			m.health[v.ID] = h
			m.mu.Unlock()
		}
		for id := range known {
			if !now[id] {
				m.stop(id)
			}
		}
		known = now
	}
}

func (m *Manager) ping(ctx context.Context, ip string) error {
	if ip == "" {
		return fmt.Errorf("no private address yet")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(ip, AdminPort)+"/ping", nil)
	if err != nil {
		return err
	}
	resp, err := m.http.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ping: HTTP %d", resp.StatusCode)
	}
	return nil
}

// List returns every edge's health.
func (m *Manager) List() []Health {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Health, 0, len(m.health))
	for _, h := range m.health {
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Node < out[j].Node })
	return out
}
