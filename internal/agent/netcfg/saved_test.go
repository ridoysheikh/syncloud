package netcfg

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/miekg/dns"
	"google.golang.org/protobuf/proto"

	"github.com/ridoysheikh/syncloud/internal/agent/docker"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// fakeDocker lists one container per entry of ips (task ID → address).
func fakeDocker(t *testing.T, ips *map[string]string) *docker.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "sc") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var out []map[string]any
		for task, ip := range *ips {
			state := "running"
			if ip == "" {
				state = "exited"
			}
			out = append(out, map[string]any{"Id": "c-" + task, "State": state,
				"Labels":          map[string]string{"syncloud.task_id": task},
				"NetworkSettings": map[string]any{"Networks": map[string]any{Network: map[string]string{"IPAddress": ip}}}})
		}
		_ = json.NewEncoder(w).Encode(out)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return docker.New(ln.Addr().String())
}

func testConfig(gen uint64, rulePorts string) *agentv1.NetworkConfig {
	return &agentv1.NetworkConfig{
		Generation: gen, NodeAddress: "10.90.0.2/16", ContainerSubnet: "10.91.2.0/24", ListenPort: 51820,
		MeshCidr: "10.90.0.0/16", ContainerCidr: "10.91.0.0/16", ServiceCidr: "10.92.0.0/16",
		Peers: []*agentv1.Peer{{NodeId: "node_1", Name: "ctl-0", PublicKey: "k", Endpoint: "192.0.2.1:51820", AllowedIps: []string{"10.90.0.1/32"}}},
		Firewall: &agentv1.Firewall{ConfirmTimeoutSeconds: 60,
			Rules: []*agentv1.FirewallRule{{Id: "r", Protocol: "tcp", Ports: rulePorts}}},
	}
}

var testDiscovery = &agentv1.Discovery{
	Generation: 4,
	Records:    []*agentv1.DNSRecord{{Name: "one.production.shop.syncloud.internal", Ips: []string{"10.91.2.5"}}},
	Services:   []*agentv1.VirtualService{{Id: "svc_1", Vip: "10.92.0.1", Ports: []*agentv1.VirtualPort{{Protocol: "tcp", Port: 8080, Backends: []string{"10.91.2.5:8080"}}}}},
}

// answer collects the one reply of a DNS query.
type answer struct {
	dns.ResponseWriter
	msg *dns.Msg
}

func (a *answer) WriteMsg(m *dns.Msg) error { a.msg = m; return nil }
func (a *answer) RemoteAddr() net.Addr      { return &net.UDPAddr{IP: net.IPv4(10, 91, 2, 9)} }

func lookup(t *testing.T, m *Manager, name string) string {
	t.Helper()
	q := new(dns.Msg)
	q.SetQuestion(dns.Fqdn(name), dns.TypeA)
	a := &answer{}
	m.dns.ServeDNS(a, q)
	if a.msg == nil || len(a.msg.Answer) != 1 {
		return ""
	}
	return a.msg.Answer[0].(*dns.A).A.String()
}

// connectedManager has applied and confirmed cfg with the controller there.
func connectedManager(t *testing.T, dir string, d *docker.Client) *Manager {
	t.Helper()
	m, err := New(dir, d, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	m.SetConnected(true)
	m.Submit(testConfig(1, "22"))
	m.noteApplied(testConfig(1, "22"))
	m.Confirm(1)
	m.SubmitDiscovery(testDiscovery)
	return m
}

func TestSavedNetworkIsRestored(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ips := map[string]string{"task_a": "10.91.2.5", "task_b": "10.91.2.6"}
	d := fakeDocker(t, &ips)
	m := connectedManager(t, dir, d)
	m.saveTick(ctx)

	n, err := New(dir, d, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(n.latest, testConfig(1, "22")) {
		t.Errorf("config: %v", n.latest)
	}
	if !proto.Equal(n.discovery, testDiscovery) {
		t.Errorf("discovery: %v", n.discovery)
	}
	if got := lookup(t, n, "one.production.shop.syncloud.internal"); got != "10.91.2.5" {
		t.Errorf("DNS answer %q", got)
	}
	if n.pendingFW != nil || !proto.Equal(n.confirmedFW, testConfig(1, "22").Firewall) {
		t.Errorf("firewall: pending %v, confirmed %v", n.pendingFW, n.confirmedFW)
	}
	if !maps.Equal(n.SavedTaskIPs(), map[string]string{"task_a": "10.91.2.5", "task_b": "10.91.2.6"}) {
		t.Errorf("task addresses: %v", n.SavedTaskIPs())
	}
}

// Without the controller nothing is saved again: after a reboot the containers
// are down, and saving then would forget what has to come back.
func TestDisconnectedAgentKeepsTheSavedAddresses(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ips := map[string]string{"task_a": "10.91.2.5"}
	d := fakeDocker(t, &ips)
	m := connectedManager(t, dir, d)
	m.saveTick(ctx)
	m.SetConnected(false)
	ips = map[string]string{"task_a": ""} // stopped
	m.saveTick(ctx)
	if err := m.save(); err != nil { // the agent stops
		t.Fatal(err)
	}
	n, err := New(dir, d, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := n.SavedTaskIPs()["task_a"]; got != "10.91.2.5" {
		t.Errorf("saved address %q", got)
	}
}

func TestUnconfirmedFirewallIsNotSaved(t *testing.T) {
	dir := t.TempDir()
	m := connectedManager(t, dir, nil)
	m.Submit(testConfig(2, "2222"))
	m.noteApplied(testConfig(2, "2222"))
	if m.pendingFW == nil {
		t.Fatal("the change should await confirmation")
	}
	if err := m.save(); err != nil {
		t.Fatal(err)
	}
	n, err := New(dir, nil, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	if n.latest.GetGeneration() != 2 || n.latest.GetFirewall().GetRules()[0].GetPorts() != "22" {
		t.Errorf("saved generation %d with port %s; want 2 with the confirmed 22", n.latest.GetGeneration(), n.latest.GetFirewall().GetRules()[0].GetPorts())
	}
}

// A first firewall that was never confirmed has nothing safe to fall back to.
func TestNothingSavedBeforeTheFirstConfirm(t *testing.T) {
	dir := t.TempDir()
	m, err := New(dir, nil, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	m.Submit(testConfig(1, "22"))
	m.noteApplied(testConfig(1, "22"))
	if err := m.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, savedFile)); !os.IsNotExist(err) {
		t.Errorf("saved: %v", err)
	}
}

func TestDamagedSaveIsIgnored(t *testing.T) {
	dir := t.TempDir()
	m := connectedManager(t, dir, nil)
	if err := m.save(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, savedFile)
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{
		"random bytes": {9, 200, 13, 7, 255, 0, 31, 8, 99, 2},
		"cut off":      whole[:len(whole)-20],
		"empty":        {},
	} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		n, err := New(dir, nil, quiet, true)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := n.restore(); err == nil || n.latest != nil {
			t.Errorf("%s: restored %v (%v)", name, n.latest, err)
		}
	}
}

func TestSaveIsPrivate(t *testing.T) {
	dir := t.TempDir()
	m := connectedManager(t, dir, nil)
	if err := m.save(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, savedFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
}
