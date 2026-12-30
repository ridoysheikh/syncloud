package main

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/config"
	"github.com/ridoysheikh/syncloud/internal/ha"
	"github.com/ridoysheikh/syncloud/internal/pki"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// A server that joined as a worker becomes a standby by one command.
func TestBecomeStandby(t *testing.T) {
	agentDir, data := t.TempDir(), filepath.Join(t.TempDir(), "data")
	ca, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key, csr, err := pki.NewNodeKey("w-01")
	if err != nil {
		t.Fatal(err)
	}
	cert, _, err := ca.SignNodeCSR(csr, "node_w01")
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{
		"agent.json": []byte(`{"nodeId":"node_w01","name":"w-01","gateway":"10.90.0.1:7443"}`),
		"node.key":   key, "node.crt": cert, "ca.crt": ca.CertPEM,
	} {
		if err := os.WriteFile(filepath.Join(agentDir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"become-standby", "--data-dir", data, "--agent-data-dir", agentDir}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	got, err := ha.ReadLocal(data)
	if err != nil || got == nil || *got != (ha.Local{Self: "node_w01", AgentDir: agentDir}) {
		t.Fatalf("recorded %+v, %v", got, err)
	}
	if err := run(args); err != nil {
		t.Fatalf("running it again: %v", err)
	}
	// Never over a controller's own data.
	used := t.TempDir()
	if err := os.WriteFile(filepath.Join(used, "syncloud.db"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"become-standby", "--data-dir", used, "--agent-data-dir", agentDir}); err == nil {
		t.Fatal("turned a controller with data into a standby")
	}
	if err := run([]string{"become-standby", "--data-dir", t.TempDir(), "--agent-data-dir", t.TempDir()}); err == nil {
		t.Fatal("a server that never joined became a standby")
	}
}

// What is the same for the whole cluster comes from the leader's settings; a
// server's own addresses, and what was set on it, stay its own.
func TestStandbyTakesTheLeadersSettings(t *testing.T) {
	leader := `# SynCloud controller settings
SYNCLOUD_DATA_DIR=/var/lib/syncloud
SYNCLOUD_LISTEN=127.0.0.1:7070
SYNCLOUD_AGENT_LISTEN=0.0.0.0:7443
SYNCLOUD_AGENT_ADVERTISE=203.0.113.1:7443
SYNCLOUD_PUBLIC_IP=203.0.113.1
SYNCLOUD_BASE_DOMAIN=example.com
SYNCLOUD_ACME_EMAIL=ops@example.com
SYNCLOUD_DNS_RESOLVERS="192.0.2.53:53"
OTHER=1
`
	own := map[string]string{"SYNCLOUD_ACME_EMAIL": "me@example.com", "SYNCLOUD_BASE_DOMAIN": ""}
	got := sharedSettings(leader, func(k string) string { return own[k] })
	want := map[string]string{"SYNCLOUD_BASE_DOMAIN": "example.com", "SYNCLOUD_DNS_RESOLVERS": "192.0.2.53:53"}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// A standby that took over passes the cluster's settings on, so that the next
// one has them too.
func TestSettingsSurviveASecondTakeover(t *testing.T) {
	data := t.TempDir()
	system := filepath.Join(t.TempDir(), "controller.env")
	if err := os.WriteFile(system, []byte("SYNCLOUD_PUBLIC_IP=203.0.113.2\nSYNCLOUD_ACME_EMAIL=me@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := settingsToShare(data, system); got != system {
		t.Fatalf("the first leader shares %s, not its own settings", got)
	}
	copied := filepath.Join(data, "host", "controller.env")
	if err := os.MkdirAll(filepath.Dir(copied), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copied, []byte("SYNCLOUD_PUBLIC_IP=203.0.113.1\nSYNCLOUD_ACME_EMAIL=ops@example.com\nSYNCLOUD_BASE_DOMAIN=example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "SYNCLOUD_PUBLIC_IP=203.0.113.2\nSYNCLOUD_ACME_EMAIL=me@example.com\nSYNCLOUD_BASE_DOMAIN=example.com\n"
	for range 2 {
		b, err := os.ReadFile(settingsToShare(data, system))
		if err != nil || string(b) != want {
			t.Fatalf("shared %q, %v", b, err)
		}
	}
}

// With two controllers nothing can vote, so a person orders the standby to
// lead.
func TestTakeOver(t *testing.T) {
	standby := func(voters int, leads bool) string {
		dir := t.TempDir()
		c := ha.Cluster{Leader: "ctl-0"}
		for _, id := range []string{"node_a", "node_b", "node_c"}[:voters] {
			c.Voters = append(c.Voters, ha.Voter{ID: id, Role: ha.Standby})
		}
		if err := ha.WriteCluster(dir, c); err != nil {
			t.Fatal(err)
		}
		if err := ha.WriteLocal(dir, ha.Local{Self: "node_b", AgentDir: "/agent", Leads: leads}); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	two := standby(2, false)
	if err := run([]string{"take-over", "--data-dir", two, "--yes"}); err != nil {
		t.Fatal(err)
	}
	l, err := ha.ReadLocal(two)
	if err != nil || !l.Takeover {
		t.Fatalf("not recorded: %+v %v", l, err)
	}
	// The election, started as runRoles starts it, then leads.
	node, err := ha.Start(context.Background(), ha.Config{
		ID: l.Self, Peers: []ha.Peer{{ID: "node_a", Role: ha.Standby}, {ID: "node_b", Role: ha.Standby}},
		Bootstrap: l.Leads, Takeover: l.Takeover, Timeout: 100 * time.Millisecond,
		Status: func() ha.Status { return ha.Status{Complete: true, Epoch: 5} },
		Query:  func(context.Context, ha.Peer) (ha.Status, error) { return ha.Status{}, context.DeadlineExceeded },
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer node.Stop()
	select {
	case epoch := <-node.Lead():
		if epoch <= 5 {
			t.Errorf("took over with epoch %d, not above the old leader's", epoch)
		}
	case <-time.After(2 * time.Second):
		t.Error("take-over records it, but the standby never leads")
	}
	for name, dir := range map[string]string{
		"the leader": standby(2, true), "with a vote": standby(3, false), "a single controller": t.TempDir(),
	} {
		if err := run([]string{"take-over", "--data-dir", dir, "--yes"}); err == nil {
			t.Errorf("take over allowed on %s", name)
		}
	}
	// Without --yes it asks, and "no" leaves everything as it was.
	asked := standby(2, false)
	in, out, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = in
	defer func() { os.Stdin = old }()
	_, _ = out.WriteString("no\n")
	out.Close()
	if err := run([]string{"take-over", "--data-dir", asked}); err == nil {
		t.Fatal("took over without a yes")
	}
	if l, _ := ha.ReadLocal(asked); l.Takeover {
		t.Fatal("recorded without a yes")
	}
}

// A standby older than the data it holds does not offer itself.
func TestOlderStandbyDoesNotOfferItself(t *testing.T) {
	dir := t.TempDir()
	h := &standbys{cfg: config.Controller{DataDir: dir}}
	write := func(schema int64) {
		if err := ha.WriteCluster(dir, ha.Cluster{Schema: schema}); err != nil {
			t.Fatal(err)
		}
	}
	write(store.LatestSchema())
	if h.tooOld() {
		t.Fatal("too old for its own release")
	}
	write(store.LatestSchema() + 1)
	if !h.tooOld() {
		t.Fatal("data from a newer release is not noticed")
	}
}
