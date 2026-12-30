package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// With standbys and the images on the leader's disk there is one registry,
// and the page says why.
func TestOneRegistryIsExplained(t *testing.T) {
	leader := controllerView{Node: "ctl-0", Role: roleLeader}
	two := []controllerView{leader, {Node: "s1", Role: store.ControllerStandby, Copy: true}}
	said := func(voters []controllerView, onDisk bool) bool {
		return slices.ContainsFunc(controllerState(voters, onDisk).Notes, func(n string) bool { return strings.Contains(n, "registry") })
	}
	if !said(two, true) {
		t.Error("images on disk with a standby: nothing explains the single registry")
	}
	if said(two, false) || said([]controllerView{leader}, true) {
		t.Error("the note shows where there is nothing to explain")
	}
}
