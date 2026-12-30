package workload

import (
	"io"
	"log/slog"
	"testing"
	"time"
)

// A reconciler that stopped working shows as a queue that does not move.
func TestStalledReconcilersShow(t *testing.T) {
	now := time.Unix(1000, 0)
	m := NewManager(nil, nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.now = func() time.Time { return now }
	if got := m.Stalled(); got != 0 {
		t.Fatalf("an empty queue: %s", got)
	}
	m.Enqueue("a")
	now = now.Add(time.Minute)
	m.Enqueue("a") // asked again: the first wait counts
	m.Enqueue("b")
	now = now.Add(time.Minute)
	if got := m.Stalled(); got != 2*time.Minute {
		t.Fatalf("two waiting: %s", got)
	}
	m.dequeue(<-m.queue)
	if got := m.Stalled(); got != time.Minute {
		t.Fatalf("after a worker took the oldest: %s", got)
	}
}
