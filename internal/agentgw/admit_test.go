package agentgw

import (
	"io"
	"log/slog"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// A rehearsal takes no workers: they are told to try again, not that they
// are removed (an agent would give up for that).
func TestAdmit(t *testing.T) {
	g := New(nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	worker := store.Node{ID: "node_2", Name: "worker-1"}
	if err := g.admit(worker); err != nil {
		t.Errorf("by default: %v", err)
	}
	g.SetAllow(func(n store.Node) bool { return n.Name == "ctl-0" })
	if err := g.admit(worker); status.Code(err) != codes.Unavailable {
		t.Errorf("a worker in a drill: %v", err)
	}
	if err := g.admit(store.Node{Name: "ctl-0"}); err != nil {
		t.Errorf("the local agent: %v", err)
	}
}
