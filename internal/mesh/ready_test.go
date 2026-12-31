package mesh

import (
	"strings"
	"testing"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// "network not ready" alone sends a person looking through logs.
func TestNetworkReadySaysWhatFailed(t *testing.T) {
	m := &Manager{members: map[string]bool{"n": true}, status: map[string]*agentv1.NetworkStatus{}}
	if err := m.NetworkReady("dev"); err != nil {
		t.Fatalf("a node outside the mesh: %v", err)
	}
	if err := m.NetworkReady("n"); err == nil || m.Problem("n") != "" {
		t.Fatalf("no report yet: %v", err)
	}
	m.status["n"] = &agentv1.NetworkStatus{Error: "link up: port in use"}
	if err := m.NetworkReady("n"); err == nil || !strings.Contains(err.Error(), "link up: port in use") {
		t.Fatalf("never applied: %v", err)
	}
	m.status["n"].Generation = 3
	if err := m.NetworkReady("n"); err != nil || m.Problem("n") != "link up: port in use" {
		t.Fatalf("applied before, failing now: %v %q", err, m.Problem("n"))
	}
}
