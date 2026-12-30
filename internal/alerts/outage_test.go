package alerts

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// A controller that loses its network sees every server as down. That is one
// thing that happened, not one alert per server.
func TestOutageIsOneAlert(t *testing.T) {
	ctx := context.Background()
	m, st := newTestManager(t)
	for _, n := range []string{"w1", "w2", "w3"} {
		if _, err := st.W.ExecContext(ctx, `INSERT INTO nodes (id, name, status, cert_serial, created_at, status_at) VALUES (?, ?, 'not_ready', ?, 0, 0)`, "node_"+n, n, "s-"+n); err != nil {
			t.Fatal(err)
		}
	}
	held := []string{"w1", "w2"}
	m.Sources.Outage = func() (OutageState, bool) {
		return OutageState{Since: time.Now(), Reason: "controller-offline", Nodes: held}, len(held) > 0
	}
	if _, err := m.PutRule(ctx, Rule{Name: "Node offline", Type: "node", Severity: "critical", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	firing := func() (labels []string, message string) {
		m.Evaluate(ctx)
		active, err := m.Active(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range active {
			if a.State != "firing" {
				continue
			}
			labels = append(labels, a.Label)
			if a.Label == "Most servers cannot be reached" {
				message = a.Message
			}
		}
		slices.Sort(labels)
		return labels, message
	}
	labels, msg := firing()
	// w3 is not held: it keeps its own alert.
	if !slices.Equal(labels, []string{"Most servers cannot be reached", "node w3"}) {
		t.Fatalf("firing: %v", labels)
	}
	for _, want := range []string{"w1, w2", "the controller cannot reach the internet", "their services and databases are left alone"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	held = nil
	if labels, _ := firing(); !slices.Equal(labels, []string{"node w1", "node w2", "node w3"}) {
		t.Fatalf("after the outage: %v", labels)
	}
}
