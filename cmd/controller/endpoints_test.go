package main

import (
	"slices"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/api"
	"github.com/ridoysheikh/syncloud/internal/ha"
	"github.com/ridoysheikh/syncloud/internal/pki"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Every agent learns where the next leader could be: each other standby, on
// the private network and on its public address. A witness never leads.
func TestAgentsLearnTheOtherControlServers(t *testing.T) {
	voters := []ha.Voter{
		{ID: "n1", Name: "ctl-0", Role: ha.Standby, Gateway: "10.90.0.1:7443"},
		{ID: "n2", Name: "w-01", Role: ha.Standby, Gateway: "10.90.0.2:7443"},
		{ID: "n3", Name: "w-02", Role: ha.Witness, Gateway: "10.90.0.3:7443"},
	}
	nets := []store.NodeNetwork{{NodeName: "w-01", Endpoint: "203.0.113.20:51820"}}
	want := []api.GatewayEndpoint{
		{Address: "10.90.0.2:7443", ServerName: pki.GatewayName},
		{Address: "203.0.113.20:7443", ServerName: pki.GatewayName},
	}
	if got := controlEndpoints(voters, "ctl-0", nets); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := controlEndpoints(nil, "ctl-0", nets); got != nil {
		t.Fatalf("a single controller adds addresses: %v", got)
	}
}
