package ingress

import (
	"context"
	"slices"
	"testing"
)

// The default load balancer is the controller and the edge pool, so a domain
// may point at all of them.
func TestExpectedIncludesEdgesAndController(t *testing.T) {
	m := New(nil, nil)
	m.ControllerAddr = func(context.Context) string { return "203.0.113.1" }
	m.EdgeNodes = func() []string { return []string{"e1", "e2", "ctl-0", "unknown"} }
	m.addrs = map[string]string{"e1": "203.0.113.2", "e2": "203.0.113.3", "ctl-0": "203.0.113.1", "w1": "203.0.113.9"}
	if got, want := m.expected(context.Background(), nil), []string{"203.0.113.1", "203.0.113.2", "203.0.113.3"}; !slices.Equal(got, want) {
		t.Errorf("default: %v, want %v", got, want)
	}
	if got := m.expected(context.Background(), []string{"w1"}); !slices.Equal(got, []string{"203.0.113.9"}) {
		t.Errorf("chosen nodes: %v", got)
	}
}
