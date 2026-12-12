package workload

import (
	"context"
	"fmt"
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

// nodeManager is a manager with one ready node and a project.
func nodeManager(t *testing.T) (*Manager, store.Environment) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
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
	return m, env
}

// runTask records a running task of the service on the node.
func runTask(t *testing.T, m *Manager, v ServiceView) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := m.st.W.ExecContext(ctx, `INSERT OR IGNORE INTO nodes (id, name, status, info, cert_serial, created_at, status_at, schedulable) VALUES ('node_1', 'ctl-0', 'ready', '{}', 'x', 0, 0, 1)`); err != nil {
		t.Fatal(err)
	}
	if err := m.st.CreateTask(ctx, store.Task{ID: "tsk_" + v.ID, ServiceID: v.ID, NodeID: "node_1", Revision: v.Revision, Desired: "running", State: store.TaskRunning, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
}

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

// "3000:8080": the number on the server may differ from the container's.
func TestNodeIPPortMapping(t *testing.T) {
	s := Spec{Image: "a", Ports: []Port{
		{Name: "web", Container: 8080, HostPort: 3000, Protocol: "tcp", NodeIP: true},
		{Name: "relay", Container: 49160, End: 49161, HostPort: 50000, Protocol: "udp", NodeIP: true},
		{Name: "same", Container: 9000, HostPort: 9000, Protocol: "tcp", NodeIP: true},
	}}
	if err := s.Normalize(); err != nil {
		t.Fatal(err)
	}
	if s.Ports[2].HostPort != 0 {
		t.Errorf("the container's own number is stored: %+v", s.Ports[2])
	}
	// What the node opens is what placement and the firewall go by.
	var opens []string
	for _, p := range s.NodePorts() {
		opens = append(opens, p.Range()+"/"+p.Protocol)
	}
	if want := []string{"3000/tcp", "50000-50001/udp", "9000/tcp"}; !slices.Equal(opens, want) {
		t.Errorf("the node opens %v", opens)
	}
	m := &Manager{}
	var got []string
	for _, p := range m.serviceSpec(store.Service{Name: "a"}, s, store.Task{ID: "tsk_abcdefgh1"}).Ports {
		got = append(got, fmt.Sprintf("%d:%d", p.HostPort, p.ContainerPort))
	}
	if want := []string{"3000:8080", "50000:49160", "50001:49161", "9000:9000"}; !slices.Equal(got, want) {
		t.Errorf("published %v", got)
	}
	for name, spec := range map[string]Spec{
		"two ports on one number": {Image: "a", Ports: []Port{
			{Name: "a", Container: 80, HostPort: 3000, Protocol: "tcp", NodeIP: true},
			{Name: "b", Container: 3000, Protocol: "tcp", NodeIP: true}}},
		"a reserved number":   {Image: "a", Ports: []Port{{Name: "a", Container: 80, HostPort: 22, Protocol: "tcp", NodeIP: true}}},
		"past the last port":  {Image: "a", Ports: []Port{{Name: "a", Container: 100, End: 110, HostPort: 65530, Protocol: "udp", NodeIP: true}}},
		"not on the node IP":  {Image: "a", Ports: []Port{{Name: "a", Container: 80, HostPort: 3000, Protocol: "tcp"}}},
		"on the host network": {Image: "a", Network: NetworkHost, Ports: []Port{{Name: "a", Container: 80, HostPort: 3000, Protocol: "tcp"}}},
	} {
		if err := spec.Normalize(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// While a new number rolls out, an old task still answers on the old one.
func TestNodeIPAddressesFollowEachTasksRevision(t *testing.T) {
	ctx := context.Background()
	m, env := nodeManager(t)
	spec := Spec{Image: "app:1", Ports: []Port{{Name: "game", Container: 8080, HostPort: 3000, Protocol: "tcp", NodeIP: true}}}
	v, _, err := m.Apply(ctx, env, "web", spec, 1, "test")
	if err != nil {
		t.Fatal(err)
	}
	runTask(t, m, v)
	spec.Ports = []Port{{Name: "game", Container: 8080, HostPort: 4000, Protocol: "tcp", NodeIP: true}}
	if _, _, err = m.Apply(ctx, env, "web", spec, 1, "test"); err != nil {
		t.Fatal(err)
	}
	rs, err := m.Routing(ctx, v.ID, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].HostPort != 4000 || !slices.Equal(rs[0].Addresses, []string{"tcp://203.0.113.9:3000"}) {
		t.Errorf("routing %+v", rs[0])
	}
}

// The service's port opens its own firewall rule, with its allowed clients,
// and a server where another program listens is left out.
func TestNodeIPPortFirewallAndUsage(t *testing.T) {
	ctx := context.Background()
	m, env := nodeManager(t)
	spec := Spec{Image: "app:1", Ports: []Port{{Name: "game", Container: 8080, HostPort: 3000, Protocol: "tcp", NodeIP: true}}}
	v, _, err := m.Apply(ctx, env, "web", spec, 1, "test")
	if err != nil {
		t.Fatal(err)
	}
	changed := 0
	m.OnNodePorts = func() { changed++ }
	if _, err := m.SetRouting(ctx, v.ID, map[string]RoutingInput{"game": {Allow: []string{"203.0.113.7"}}}, "example.com"); err != nil {
		t.Fatal(err)
	}
	if changed == 0 {
		t.Error("the firewalls were not told")
	}
	runTask(t, m, v)
	got := m.NodePorts(ctx)["node_1"]
	if len(got) != 1 || got[0].Range() != "3000" || got[0].Service != "shop/production/web" || got[0].PortName != "game" ||
		!slices.Equal(got[0].Allow, []string{"203.0.113.7/32"}) {
		t.Fatalf("firewall ports %+v", got)
	}
	rs, err := m.Routing(ctx, v.ID, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].HostPort != 3000 || !slices.Equal(rs[0].Allow, []string{"203.0.113.7/32"}) || !slices.Equal(rs[0].Addresses, []string{"tcp://203.0.113.9:3000"}) {
		t.Errorf("routing %+v", rs[0])
	}
	// Moving the port behind the load balancer and back keeps the clients it
	// was limited to.
	lb := spec
	lb.Ports = []Port{{Name: "game", Container: 8080, Protocol: "tcp"}}
	if _, _, err = m.Apply(ctx, env, "web", lb, 1, "test"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = m.Apply(ctx, env, "web", spec, 1, "test"); err != nil {
		t.Fatal(err)
	}
	if rs, err = m.Routing(ctx, v.ID, "example.com"); err != nil || !slices.Equal(rs[0].Allow, []string{"203.0.113.7/32"}) {
		t.Errorf("allowed clients after moving back: %+v %v", rs, err)
	}
	// Another program on the server holds 4000: the task can't go there.
	m.Listening = func(node, protocol string, lo, hi int) string {
		if node == "ctl-0" && protocol == "tcp" && lo <= 4000 && hi >= 4000 {
			return "nginx"
		}
		return ""
	}
	busy := Spec{Image: "app:1", Ports: []Port{{Name: "a", Container: 80, HostPort: 4000, Protocol: "tcp", NodeIP: true}}}
	if err := busy.Normalize(); err != nil {
		t.Fatal(err)
	}
	if node, why := m.place(ctx, busy, "svc_other", 1, false); node != "" || !strings.Contains(why, "in use") {
		t.Errorf("placed on %q (%s)", node, why)
	}
}
