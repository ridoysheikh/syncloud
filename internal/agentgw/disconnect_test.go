package agentgw

import (
	"io"
	"log/slog"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// A retired controller drops its workers, so that they look for the new one.
func TestDisconnect(t *testing.T) {
	g := New(nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	local := newSession(store.Node{ID: "node_1", Name: "ctl-0"})
	worker := newSession(store.Node{ID: "node_2", Name: "w1"})
	g.sessions["node_1"], g.sessions["node_2"] = local, worker
	drop := func(n store.Node) bool { return n.Name != "ctl-0" }
	g.Disconnect(drop)
	g.Disconnect(drop) // again: nothing to do
	select {
	case <-worker.drop:
	default:
		t.Error("the worker's stream goes on")
	}
	select {
	case <-local.drop:
		t.Error("the local agent was dropped")
	default:
	}
}
