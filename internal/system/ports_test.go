package system

import (
	"slices"
	"testing"
)

// Opening a public port must not change the Traefik that carries HTTP and
// the agents' connections: a changed spec restarts it.
func TestPublicPortsDoNotRestartTraefik(t *testing.T) {
	c := Config{HTTPAddr: ":80", HTTPSAddr: ":443"}
	before := traefikSpec(c).Command
	if portsSpec(c) != nil {
		t.Fatal("a port proxy runs with no public port")
	}
	c.PortEntrypoints = map[string]string{"udp-3478": ":3478/udp"}
	if !slices.Equal(before, traefikSpec(c).Command) {
		t.Fatal("a public port changed the HTTP Traefik")
	}
	if s := portsSpec(c); s == nil || !slices.Contains(s.Command, "--entrypoints.udp-3478.address=:3478/udp") {
		t.Fatalf("port proxy: %v", s)
	}
}
