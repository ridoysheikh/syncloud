package alerts

import (
	"context"
	"strings"
	"testing"
)

// A node that reports but cannot set up its network looks Ready while nothing
// works on it.
func TestNodeNetworkFailureIsAnAlert(t *testing.T) {
	ctx := context.Background()
	m, st := newTestManager(t)
	if _, err := st.W.ExecContext(ctx, `INSERT INTO nodes (id, name, status, cert_serial, created_at, status_at) VALUES ('node_a', 'a', 'ready', 's', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	problem := "DNS server on 10.91.1.1: address already in use"
	m.Sources.NodeNetwork = func(string) string { return problem }
	if _, err := m.PutRule(ctx, Rule{Name: "Node offline", Type: "node", Severity: "critical", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	active := func() (out []string) {
		m.Evaluate(ctx)
		list, err := m.Active(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range list {
			if a.State == "firing" {
				out = append(out, a.Label+": "+a.Message)
			}
		}
		return out
	}
	if got := active(); len(got) != 1 || !strings.Contains(got[0], problem) {
		t.Fatalf("firing: %v", got)
	}
	problem = ""
	if got := active(); len(got) != 0 {
		t.Fatalf("after it recovers: %v", got)
	}
}
