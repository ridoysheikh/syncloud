package api

import (
	"slices"
	"testing"
)

// The default load balancer's domains are ready pointing at any of its
// addresses, so adding an edge turns no domain red. A project's own load
// balancers must all be listed, as before.
func TestSubsetIsAccepted(t *testing.T) {
	all := []string{"203.0.113.1", "203.0.113.2"}
	for _, c := range []struct {
		name           string
		addrs          []string
		every          bool
		ready, partial bool
		missing        int
	}{
		{"one of them", []string{"203.0.113.1"}, false, true, false, 1},
		{"all of them", all, false, true, false, 0},
		{"one and a stranger", []string{"203.0.113.1", "198.51.100.1"}, false, false, true, 1},
		{"a stranger", []string{"198.51.100.1"}, false, false, false, 2},
		{"nothing", nil, false, false, false, 2},
		{"chosen nodes, one of them", []string{"203.0.113.1"}, true, false, true, 1},
		{"chosen nodes, all", all, true, true, false, 0},
	} {
		got := domainCheck{Targets: all, Addresses: slices.Clone(c.addrs), Missing: []string{}}
		got.judge(c.every)
		if got.Ready != c.ready || got.Partial != c.partial || len(got.Missing) != c.missing {
			t.Errorf("%s: ready %v partial %v missing %v", c.name, got.Ready, got.Partial, got.Missing)
		}
	}
}
