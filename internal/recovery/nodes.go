package recovery

import (
	"sync"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/nodes"
)

// NodeTracker remembers which data volumes each node said it holds.
type NodeTracker struct {
	mu      sync.Mutex
	volumes map[string]map[string]bool
}

// Hooks follow the agents' connections.
func (t *NodeTracker) Hooks() agentgw.Hooks {
	return agentgw.Hooks{OnConnect: func(c agentgw.Conn) {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.volumes == nil {
			t.volumes = map[string]map[string]bool{}
		}
		if !c.Hello.GetReportsVolumes() {
			delete(t.volumes, c.Node.ID)
			return
		}
		set := map[string]bool{}
		for _, v := range c.Hello.GetVolumes() {
			set[v] = true
		}
		t.volumes[c.Node.ID] = set
	}}
}

// Report is what the nodes say now.
func (t *NodeTracker) Report(all []nodes.View) dbs.NodeReport {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := dbs.NodeReport{Connected: map[string]bool{}, Volumes: map[string]map[string]bool{}}
	for _, n := range all {
		r.All = append(r.All, n.ID)
		if n.Connected {
			r.Connected[n.ID] = true
		}
		if v, ok := t.volumes[n.ID]; ok {
			r.Volumes[n.ID] = v
		}
	}
	return r
}
