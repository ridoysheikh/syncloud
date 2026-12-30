package traefik

import (
	"encoding/json"
	"slices"
	"testing"
)

// A standby controller's load balancer passes everything to the leader: the
// dashboard and API as any edge does, and the registry and Git too. Other
// edge nodes still leave those two to the controller's own Traefik.
func TestStandbyLoadBalancerPassesEverythingToTheLeader(t *testing.T) {
	p := &Provider{ControllerURL: "http://127.0.0.1:7070", BaseDomain: func() string { return "example.com" },
		RegistryURL: "http://127.0.0.1:5000", RegistryEntrypoint: "127.0.0.1:5003",
		GitHost: func() string { return "git.example.com" }, GitServerURL: "http://127.0.0.1:3002",
		MeshControllerURL: func() string { return "http://10.90.0.1:7070" },
		EdgePool:          func(string) bool { return true },
		ControlPeer:       func(n string) bool { return n == "w-01" }}
	part := func(node string) (routers, services map[string]struct {
		Service      string   `json:"service"`
		EntryPoints  []string `json:"entryPoints"`
		LoadBalancer struct {
			Servers []Server `json:"servers"`
		} `json:"loadBalancer"`
	}) {
		b, _ := json.Marshal(p.EdgeConfig(node)["http"])
		var out struct {
			Routers, Services map[string]struct {
				Service      string   `json:"service"`
				EntryPoints  []string `json:"entryPoints"`
				LoadBalancer struct {
					Servers []Server `json:"servers"`
				} `json:"loadBalancer"`
			}
		}
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		return out.Routers, out.Services
	}
	routers, services := part("w-01")
	for _, name := range []string{"syncloud-registry", "syncloud-git"} {
		r, ok := routers[name]
		if !ok {
			t.Fatalf("no %s router on the standby", name)
		}
		if !slices.Equal(r.EntryPoints, []string{"websecure"}) {
			t.Errorf("%s listens on %v", name, r.EntryPoints)
		}
		s := services[r.Service].LoadBalancer.Servers
		if len(s) != 1 || s[0].URL != "http://10.90.0.1:7070" {
			t.Errorf("%s goes to %v, not the leader", name, s)
		}
	}
	routers, _ = part("edge1")
	for _, name := range []string{"syncloud-registry", "syncloud-git"} {
		if _, ok := routers[name]; ok {
			t.Errorf("an ordinary edge serves %s", name)
		}
	}
}

// A standby that runs a registry serves images itself, so that they can be
// pulled while the leader is down. Its token requests go to the program
// beside it, which asks the leader and answers alone without one.
func TestStandbyServesItsOwnRegistry(t *testing.T) {
	p := &Provider{ControllerURL: "http://127.0.0.1:7070", BaseDomain: func() string { return "example.com" },
		RegistryURL: "http://127.0.0.1:5000", RegistryEntrypoint: "127.0.0.1:5003",
		MeshControllerURL: func() string { return "http://10.90.0.1:7070" },
		EdgePool:          func(string) bool { return true },
		ControlPeer:       func(n string) bool { return n == "s1" || n == "s2" },
		LocalRegistry:     func(n string) bool { return n == "s1" || n == "e1" }}
	get := func(node string) (routers map[string]Router, services map[string]Service) {
		b, _ := json.Marshal(p.EdgeConfig(node)["http"])
		var out HTTPConfig
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		return out.Routers, out.Services
	}
	routers, services := get("s1")
	url := func(router string) string {
		servers := services[routers[router].Service].LoadBalancer.Servers
		if len(servers) != 1 {
			return ""
		}
		return servers[0].URL
	}
	token := routers["syncloud-registry-token"]
	if got := url("syncloud-registry"); got != "http://127.0.0.1:5000" {
		t.Errorf("registry: %q", got)
	}
	if got := url("syncloud-registry-token"); got != "http://127.0.0.1:7070" || token.Rule != "Host(`example.com`) && Path(`/api/v1/registry/token`)" || token.Priority <= len("Host(`example.com`)") || token.TLS == nil {
		t.Errorf("token: %q %+v", got, token)
	}
	if got := url("syncloud-dashboard"); got != "http://10.90.0.1:7070" {
		t.Errorf("dashboard: %q", got)
	}
	// Without a registry of its own, and on any other edge, nothing changes.
	for _, node := range []string{"s2", "e1"} {
		routers, services = get(node)
		if _, ok := routers["syncloud-registry-token"]; ok {
			t.Errorf("%s: has the token route", node)
		}
	}
	routers, services = get("s2")
	if got := url("syncloud-registry"); got != "http://10.90.0.1:7070" {
		t.Errorf("standby without a registry: %q", got)
	}
}
