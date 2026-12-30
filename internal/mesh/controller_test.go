package mesh

import (
	"slices"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// Every controller's server opens what a leader serves, so that a takeover
// finds the doors open. Other workers don't.
func TestControllersOpenTheControllerPorts(t *testing.T) {
	opts := Options{ControllerPorts: []string{"443"}, Controllers: func() []string { return []string{"ctl-0", "w-1"} }}
	open := func(name string) bool {
		fw := FirewallFor(store.NodeNetwork{NodeID: name, NodeName: name}, nil, nil, opts)
		for _, r := range fw.Rules {
			if r.Id == "builtin:controller-443" {
				return true
			}
		}
		return false
	}
	got := []string{}
	for _, name := range []string{"ctl-0", "w-1", "w-2"} {
		if open(name) {
			got = append(got, name)
		}
	}
	if !slices.Equal(got, []string{"ctl-0", "w-1"}) {
		t.Fatalf("controller ports open on %v", got)
	}
}
