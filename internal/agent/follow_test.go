package agent

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/ctladdr"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/pki"
)

func TestFollowAfterThreeRounds(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		round int
		last  time.Time
		want  bool
	}{{0, time.Time{}, false}, {2, time.Time{}, false}, {3, time.Time{}, true}, {9, now.Add(-10 * time.Second), false}, {9, now.Add(-16 * time.Second), true}} {
		if got := followDue(c.round, c.last, now); got != c.want {
			t.Errorf("round %d: %v", c.round, got)
		}
	}
}

// An agent that cannot reach its controller reads the address file through
// the link it was given, and moves only for a newer one signed by its
// cluster.
func TestFollowTheController(t *testing.T) {
	ctx := context.Background()
	ca, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body, status := []byte(nil), 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write(body)
	}))
	defer srv.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, caFile), ca.CertPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(`{"nodeId":"node_1","name":"w1","controller":"https://old","gateway":"198.51.100.1:7443"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &agentLink{dataDir: dir, log: slog.New(slog.NewTextHandler(io.Discard, nil)), state: State{NodeID: "node_1", Name: "w1", Controller: "https://old", Gateway: "198.51.100.1:7443"}}
	if a.follow(ctx) {
		t.Error("followed without a link")
	}
	a.setFollow(&agentv1.FollowAddress{Url: srv.URL, ClusterId: "clu_1"})
	at := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	file := func(cluster string, epoch int, issued time.Time, gateway string, by *pki.CA) []byte {
		b, err := ctladdr.Seal(ctladdr.Address{ClusterID: cluster, Epoch: epoch, IssuedAt: issued, Controller: "https://new",
			Gateways: []ctladdr.Endpoint{{Address: gateway}}}, by.Sign)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	body = file("clu_1", 2, at, "203.0.113.50:7443", ca)
	if !a.follow(ctx) {
		t.Fatal("did not follow")
	}
	eps := a.endpoints()
	if len(eps) != 1 || eps[0].Address != "203.0.113.50:7443" {
		t.Errorf("endpoints %+v", eps)
	}
	saved, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil || !strings.Contains(string(saved), "203.0.113.50:7443") || !strings.Contains(string(saved), "https://new") || !strings.Contains(string(saved), srv.URL) {
		t.Errorf("saved: %s %v", saved, err)
	}
	if a.follow(ctx) {
		t.Error("the same file moved it again")
	}
	for name, c := range map[string]struct {
		body   []byte
		status int
	}{
		"another signer":  {file("clu_1", 3, at.Add(time.Hour), "192.0.2.1:1", stranger), 200},
		"another cluster": {file("clu_2", 3, at.Add(time.Hour), "192.0.2.1:1", ca), 200},
		"an older epoch":  {file("clu_1", 1, at.Add(time.Hour), "192.0.2.1:1", ca), 200},
		"an older file":   {file("clu_1", 2, at.Add(-time.Hour), "192.0.2.1:1", ca), 200},
		"too large":       {append(file("clu_1", 3, at.Add(time.Hour), "192.0.2.1:1", ca), []byte(strings.Repeat(" ", 1<<17))...), 200},
		"an error page":   {file("clu_1", 3, at.Add(time.Hour), "192.0.2.1:1", ca), 403},
		"no gateways": {func() []byte {
			b, _ := ctladdr.Seal(ctladdr.Address{ClusterID: "clu_1", Epoch: 3, IssuedAt: at.Add(time.Hour)}, ca.Sign)
			return b
		}(), 200},
	} {
		body, status = c.body, c.status
		if a.follow(ctx) || a.endpoints()[0].Address != "203.0.113.50:7443" {
			t.Errorf("%s was followed", name)
		}
	}
	// A new link for the same cluster keeps what was already seen.
	a.setFollow(&agentv1.FollowAddress{Url: srv.URL + "/again", ClusterId: "clu_1"})
	body, status = file("clu_1", 2, at, "192.0.2.1:1", ca), 200
	if a.follow(ctx) {
		t.Error("an old file counted again with a new link")
	}
}
