package metrics

import (
	"io"
	"log/slog"
	"testing"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// Dashboards list how much each resource transfers now, from the two newest
// samples of each container's counters.
func TestRatesFromTheLastTwoSamples(t *testing.T) {
	s := New("", slog.New(slog.NewTextHandler(io.Discard, nil)))
	sample := func(at int64, rx, tx, read, write uint64) []*agentv1.TaskMetrics {
		return []*agentv1.TaskMetrics{{TaskId: "task_a", AtUnixMs: at, NetRxBytes: rx, NetTxBytes: tx, BlockReadBytes: read, BlockWriteBytes: write}}
	}
	s.Add("w1", sample(10_000, 1000, 2000, 0, 0))
	if r := s.Rates("task_a"); r != (Rates{}) {
		t.Fatalf("one sample has no rate: %+v", r)
	}
	s.Add("w1", sample(20_000, 11_000, 2500, 4096, 100))
	if r, want := s.Rates("task_a"), (Rates{NetIn: 1000, NetOut: 50, DiskRead: 409.6, DiskWrite: 10}); r != want {
		t.Fatalf("rates = %+v, want %+v", r, want)
	}
	// A restarted container counts from zero again: no negative rate.
	s.Add("w1", sample(30_000, 5, 3000, 0, 0))
	if r := s.Rates("task_a"); r.NetIn != 0 || r.NetOut != 50 {
		t.Fatalf("after a restart: %+v", r)
	}
}
