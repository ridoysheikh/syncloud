package main

import (
	"strconv"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/agent/netcfg"
	"github.com/ridoysheikh/syncloud/internal/config"
	"github.com/ridoysheikh/syncloud/internal/ports"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// Every node's agent already listens on its private address, where round trips
// are measured, so the controllers' port (their copy and their vote, the
// witness's too) must be another one, and no service or database may take it.
func TestControllersHaveAPortOfTheirOwn(t *testing.T) {
	cfg, err := config.LoadController(nil)
	if err != nil {
		t.Fatal(err)
	}
	if strconv.Itoa(cfg.HAPort) == netcfg.ProbePort {
		t.Errorf("the controllers use port %d, where every agent already listens", cfg.HAPort)
	}
	if _, who := workload.HostReserved("tcp", cfg.HAPort, cfg.HAPort); who == "" {
		t.Errorf("a service on the host network may take port %d", cfg.HAPort)
	}
	var l ports.Ledger
	held := false
	for _, r := range l.ReservedList() {
		held = held || r.Ports == strconv.Itoa(cfg.HAPort) && r.Protocol == "tcp"
	}
	if !held {
		t.Errorf("port %d can be published", cfg.HAPort)
	}
}
