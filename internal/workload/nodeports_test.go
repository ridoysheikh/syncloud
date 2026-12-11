package workload

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/ports"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// A web app with a TURN server: HTTP through the load balancer, the TURN
// ports on the node's own IP, in one service on the private network.
func turnSpec() Spec {
	return Spec{Image: "app:1", Ports: []Port{
		{Name: "http", Container: 8080},
		{Name: "stun", Container: 3478, Protocol: "udp", NodeIP: true},
		{Name: "relay", Container: 49160, End: 49162, Protocol: "udp", NodeIP: true},
	}}
}

func TestNodeIPPortSpec(t *testing.T) {
	s := turnSpec()
	if err := s.Normalize(); err != nil {
		t.Fatal(err)
	}
	if got := s.NodePorts(); len(got) != 2 || got[0].Name != "stun" || got[1].Range() != "49160-49162" {
		t.Fatalf("node ports %+v", got)
	}
	host := Spec{Image: "a", Network: NetworkHost, Ports: []Port{{Name: "a", Container: 3478, Protocol: "udp", NodeIP: true}}}
	if err := host.Normalize(); err != nil {
		t.Fatal(err)
	}
	if host.Ports[0].NodeIP || len(host.NodePorts()) != 1 {
		t.Fatalf("on the host network every port is the node's: %+v", host.Ports)
	}
	// Two protocols on one number need no names.
	two := Spec{Image: "a", Ports: []Port{{Container: 3478, Protocol: "udp", NodeIP: true}, {Container: 3478, Protocol: "tcp", NodeIP: true}}}
	if err := two.Normalize(); err != nil {
		t.Fatal(err)
	}
	for name, ps := range map[string][]Port{
		"http on the node IP": {{Name: "a", Container: 8080, NodeIP: true}},
		"a reserved port":     {{Name: "a", Container: 443, Protocol: "udp", NodeIP: true}},
		"its own overlap":     {{Name: "a", Container: 10, End: 20, Protocol: "tcp", NodeIP: true}, {Name: "b", Container: 15, Protocol: "tcp", NodeIP: true}},
		"too many to publish": {{Name: "a", Container: 40000, End: 40500, Protocol: "udp", NodeIP: true}},
	} {
		s := Spec{Image: "a", Ports: ps}
		if err := s.Normalize(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestNodeIPPortTask(t *testing.T) {
	s := turnSpec()
	if err := s.Normalize(); err != nil {
		t.Fatal(err)
	}
	m := &Manager{NodeIP: func(string) string { return "203.0.113.9" }}
	// A job run of the service takes none of them.
	if run := m.RunSpec(store.Service{Name: "web"}, s, store.Task{ID: "run_abcdefgh1", NodeID: "n"}); len(run.Ports) != 0 {
		t.Errorf("a job run publishes %v", run.Ports)
	}
	ts := m.serviceSpec(store.Service{Name: "web"}, s, store.Task{ID: "tsk_abcdefgh1", NodeID: "n"})
	if ts.NetworkMode != Network {
		t.Errorf("network %q", ts.NetworkMode)
	}
	var got []string
	for _, p := range ts.Ports {
		if p.HostPort != p.ContainerPort || p.HostIp != "" {
			t.Errorf("binding %v", p)
		}
		got = append(got, Port{Container: int(p.HostPort)}.Range()+"/"+p.Protocol)
	}
	if want := []string{"3478/udp", "49160/udp", "49161/udp", "49162/udp"}; !slices.Equal(got, want) {
		t.Errorf("published %v", got)
	}
	if ts.Env["SYNCLOUD_NODE_IP"] != "203.0.113.9" {
		t.Errorf("env %v", ts.Env)
	}
}

func TestNodeIPPortRoutingAndPlacement(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus()
	reg := nodes.NewRegistry(st, bus, log)
	reg.Added(store.Node{ID: "node_1", Name: "ctl-0", Status: store.NodeReady, StatusAt: time.Now(), Schedulable: true})
	reg.Connected(ctx, "node_1", nodes.Info{CPUCores: 4, MemoryBytes: 8 << 30, DockerVersion: "28.0"})
	m := NewManager(st, nil, reg, nil, bus, log)
	m.NodeIP = func(string) string { return "203.0.113.9" }
	led := ports.New(st, log)
	led.Shared = func() []string { return []string{"ctl-0"} }
	led.Sources = []ports.Source{m.PortWants}
	m.Ports = led
	now := time.Now().UTC().Truncate(time.Second)
	env := store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}
	if err := st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", CreatedAt: now}, env); err != nil {
		t.Fatal(err)
	}
	// First the TURN port is public through the load balancer.
	lb := turnSpec()
	lb.Ports = lb.Ports[:2]
	lb.Ports[1].NodeIP = false
	v, _, err := m.Apply(ctx, env, "web", lb, 1, "test")
	if err != nil {
		t.Fatal(err)
	}
	num := 3478
	if _, err := m.SetRouting(ctx, v.ID, map[string]RoutingInput{"stun": {PublicPort: &num}}, "example.com"); err != nil {
		t.Fatal(err)
	}
	// Then it moves to the node's IP: the load balancer lets go of it.
	if v, _, err = m.Apply(ctx, env, "web", turnSpec(), 1, "test"); err != nil {
		t.Fatal(err)
	}
	if claims, err := st.ListPortClaims(ctx); err != nil || len(claims) != 0 {
		t.Errorf("the load balancer still holds %v %v", claims, err)
	}
	if _, err := m.SetRouting(ctx, v.ID, map[string]RoutingInput{"stun": {PublicPort: &num}}, "example.com"); err == nil || !strings.Contains(err.Error(), "node's IP") {
		t.Errorf("a load balancer port for a node IP port: %v", err)
	}
	if _, err := st.W.ExecContext(ctx, `INSERT INTO nodes (id, name, status, info, cert_serial, created_at, status_at, schedulable) VALUES ('node_1', 'ctl-0', 'ready', '{}', 'x', 0, 0, 1)`); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, store.Task{ID: "tsk_a", ServiceID: v.ID, NodeID: "node_1", Revision: v.Revision, Desired: "running", State: store.TaskRunning, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	rs, err := m.Routing(ctx, v.ID, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].NodeIP || !rs[1].NodeIP || rs[1].Public || !slices.Equal(rs[1].Addresses, []string{"udp://203.0.113.9:3478"}) ||
		!slices.Equal(rs[2].Addresses, []string{"udp://203.0.113.9:49160-49162"}) {
		t.Errorf("routing %+v", rs)
	}
	if got := m.NodePorts(ctx)["node_1"]; len(got) != 2 {
		t.Errorf("firewall ports %+v", got)
	}
	// One node holds the port once: another service asking for it waits.
	other := Spec{Image: "app:1", Ports: []Port{{Name: "stun", Container: 3478, Protocol: "udp", NodeIP: true}}}
	if err := other.Normalize(); err != nil {
		t.Fatal(err)
	}
	if node, why := m.place(ctx, other, "svc_other", 1, false); node != "" {
		t.Errorf("placed on %s (%s)", node, why)
	}
	other.Ports[0].Container = 3479
	if node, why := m.place(ctx, other, "svc_other", 1, false); node != "node_1" {
		t.Errorf("a free port: %q (%s)", node, why)
	}
}
