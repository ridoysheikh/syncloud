package hostaddr_test

import (
	"testing"

	"github.com/ridoysheikh/syncloud/internal/agent/netcfg"
	"github.com/ridoysheikh/syncloud/internal/hostaddr"
)

func TestInternal(t *testing.T) {
	for _, name := range []string{netcfg.Bridge, netcfg.Interface, "docker0", "br-1a2b3c4d5e6f", "veth12ab"} {
		if !hostaddr.Internal(name) {
			t.Errorf("%s holds addresses the agent needs", name)
		}
	}
	for _, name := range []string{"eth0", "ens3", "enp1s0", "bond0"} {
		if hostaddr.Internal(name) {
			t.Errorf("%s is the server's own", name)
		}
	}
}
