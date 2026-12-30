package edge

// Changing an edge's command restarts its Traefik (Phase 30a: agents that keep
// a copy of the routes get a new endpoint). The serving edges are changed one
// at a time, so the others keep serving meanwhile.

import (
	"slices"

	"github.com/ridoysheikh/syncloud/internal/agent/edgecache"
	"github.com/ridoysheikh/syncloud/internal/agentgw"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/traefik"
)

// hashes identify an edge's two containers ("" when there is none).
type hashes struct{ main, ports string }

// hello notes what a connecting agent can do and what it runs, which after a
// controller restart is the only record of it.
func (m *Manager) hello(c agentgw.Conn) {
	var h hashes
	for _, t := range c.Hello.GetTasks() {
		switch t.GetTaskId() {
		case TaskID:
			h.main = t.GetSpecHash()
		case traefik.EdgePortsTaskID:
			h.ports = t.GetSpecHash()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cached[c.Node.Name] = slices.Contains(c.Hello.GetFeatures(), edgecache.Feature)
	if h.main == "" {
		delete(m.sent, c.Node.ID) // no replica yet: nothing to interrupt
		delete(m.running, c.Node.ID)
		return
	}
	m.sent[c.Node.ID], m.running[c.Node.ID] = h, h
}

func (m *Manager) noteRunning(nodeID string, s *agentv1.TaskStatus) {
	if s.GetState() != agentv1.TaskState_TASK_STATE_RUNNING {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.running[nodeID]
	switch s.GetTaskId() {
	case TaskID:
		h.main = s.GetSpecHash()
	case traefik.EdgePortsTaskID:
		h.ports = s.GetSpecHash()
	default:
		return
	}
	m.running[nodeID] = h
}

// mayChange reports whether the node may be told to run h now.
func (m *Manager) mayChange(nodeID string, h hashes) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, had := m.sent[nodeID]
	if !had || prev == h {
		return true
	}
	if ok, known := m.answered[nodeID]; known && !ok {
		return true // it serves nothing anyway
	}
	if m.rolling != "" && m.rolling != nodeID {
		return false
	}
	m.rolling = nodeID
	return true
}

// settle records a health check, and ends the change of a node that runs what
// it was told and answers. The old container answering is not enough.
func (m *Manager) settle(nodeID string, answered bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answered[nodeID] = answered
	want, got := m.sent[nodeID], m.running[nodeID]
	if m.rolling == nodeID && answered && got.main == want.main && (want.ports == "" || got.ports == want.ports) {
		m.rolling = ""
	}
}

// abandon stops waiting for a node that cannot be told anything.
func (m *Manager) abandon(nodeID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rolling == nodeID {
		m.rolling = ""
	}
}
