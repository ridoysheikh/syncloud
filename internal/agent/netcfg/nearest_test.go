package netcfg

import (
	"slices"
	"testing"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// A node gets only the nearest copies. Without the controller nobody widens
// that list when they die, so the node goes back to all of them.
func TestAllCopiesWhileTheControllerIsAway(t *testing.T) {
	m := &Manager{log: quiet, discovery: &agentv1.Discovery{Services: []*agentv1.VirtualService{
		{Id: "web", Vip: "10.92.0.1", Ports: []*agentv1.VirtualPort{{Protocol: "tcp", Port: 80,
			Backends: []string{"10.91.1.2:80"}, AllBackends: []string{"10.91.1.2:80", "10.91.3.2:80"}}}},
		{Id: "one", Vip: "10.92.0.2", Ports: []*agentv1.VirtualPort{{Protocol: "tcp", Port: 80, Backends: []string{"10.91.1.4:80"}}}},
	}}}
	backends := func() []string { return m.services()[0].GetPorts()[0].GetBackends() }
	m.connected = true
	if got := backends(); len(got) != 1 {
		t.Errorf("with the controller: %v", got)
	}
	m.connected, m.disconnectedAt = false, time.Now()
	if got := backends(); len(got) != 1 {
		t.Errorf("a moment without it: %v", got)
	}
	m.disconnectedAt = time.Now().Add(-leaderGrace)
	if got := backends(); !slices.Equal(got, []string{"10.91.1.2:80", "10.91.3.2:80"}) {
		t.Errorf("without the controller: %v", got)
	}
	if got := m.services()[1].GetPorts()[0].GetBackends(); len(got) != 1 {
		t.Errorf("a service that was not narrowed: %v", got)
	}
	if len(m.discovery.Services[0].Ports[0].Backends) != 1 {
		t.Error("the controller's directory was changed")
	}
}
