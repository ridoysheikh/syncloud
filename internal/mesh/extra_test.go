package mesh

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/store"
)

func TestHoldersAreToldTheirFloatingIPs(t *testing.T) {
	m := &Manager{opts: Options{ExtraAddresses: func() map[string][]netip.Addr {
		return map[string][]netip.Addr{"n2": {netip.MustParseAddr("192.0.2.10")}}
	}}}
	a := store.NodeNetwork{NodeID: "n1", NodeName: "lb1", MeshIndex: 2, SubnetIndex: 2}
	b := store.NodeNetwork{NodeID: "n2", NodeName: "lb2", MeshIndex: 3, SubnetIndex: 3}
	all := []store.NodeNetwork{a, b}
	extra := m.extraAddresses()
	if got := m.config(b, all, nil, 1, extra).GetExtraAddresses(); !slices.Equal(got, []string{"192.0.2.10"}) {
		t.Errorf("holder: %v", got)
	}
	if got := m.config(a, all, nil, 1, extra).GetExtraAddresses(); len(got) != 0 {
		t.Errorf("other node: %v", got)
	}
}
