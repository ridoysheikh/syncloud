package workload

import "testing"

func TestHostNetworkSpec(t *testing.T) {
	turn := Spec{Image: "coturn/coturn", Network: NetworkHost, Ports: []Port{
		{Name: "stun", Container: 3478, Protocol: "udp"},
		{Name: "relay", Container: 49160, End: 49200, Protocol: "udp"},
	}}
	if err := turn.Normalize(); err != nil {
		t.Fatal(err)
	}
	if got := turn.Ports[1].Range(); got != "49160-49200" {
		t.Fatalf("range %q", got)
	}
	if !PortsOverlap(turn.Ports, []Port{{Container: 49200, Protocol: "udp"}}) || PortsOverlap(turn.Ports, []Port{{Container: 3478, Protocol: "tcp"}}) {
		t.Fatal("overlap")
	}
	for name, s := range map[string]Spec{
		"range on the private network": {Image: "a", Ports: []Port{{Name: "a", Container: 10, End: 20, Protocol: "udp"}}},
		"http on the host":             {Image: "a", Network: NetworkHost, Ports: []Port{{Name: "a", Container: 8080}}},
		"a reserved port":              {Image: "a", Network: NetworkHost, Ports: []Port{{Name: "a", Container: 400, End: 500, Protocol: "tcp"}}},
		"its own overlap": {Image: "a", Network: NetworkHost, Ports: []Port{
			{Name: "a", Container: 10, End: 20, Protocol: "tcp"}, {Name: "b", Container: 15, Protocol: "tcp"}}},
	} {
		if err := s.Normalize(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
