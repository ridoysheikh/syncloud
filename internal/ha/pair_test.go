package ha

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"
)

// pair starts one of two servers; peer is what the other one answers.
func pair(t *testing.T, own uint64, takeover bool, peer *Status) *Node {
	t.Helper()
	n, err := Start(context.Background(), Config{
		ID: "a", Peers: []Peer{{ID: "a", Role: Standby}, {ID: "b", Role: Standby}},
		Bootstrap: true, Takeover: takeover, Timeout: 100 * time.Millisecond,
		Status: func() Status { return Status{Complete: true, Epoch: own} },
		Query: func(context.Context, Peer) (Status, error) {
			if peer == nil {
				return Status{}, context.DeadlineExceeded
			}
			return *peer, nil
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return n
}

func led(n *Node) (uint64, bool) {
	select {
	case e := <-n.Lead():
		return e, true
	case <-time.After(200 * time.Millisecond):
		return 0, false
	}
}

// With two servers a restart is the same leadership: it must not outrank a
// standby that took over while this one was away.
func TestRestartKeepsTheEpoch(t *testing.T) {
	if e, ok := led(pair(t, 500, false, nil)); !ok || e != 500 {
		t.Fatalf("epoch %d (%v), want the same 500", e, ok)
	}
	if e, ok := led(pair(t, 0, false, nil)); !ok || e == 0 {
		t.Fatalf("first leadership: epoch %d (%v)", e, ok)
	}
}

func TestTakeOverRaisesTheEpoch(t *testing.T) {
	if e, ok := led(pair(t, 500, true, &Status{Leading: true, Epoch: 500})); !ok || e <= 500 {
		t.Fatalf("epoch %d (%v), want above 500", e, ok)
	}
}

func TestReplacedLeaderDoesNotLead(t *testing.T) {
	n := pair(t, 500, false, &Status{Leading: true, Epoch: 900})
	if e, ok := led(n); ok {
		t.Fatalf("it leads with epoch %d although the other one took over", e)
	}
	if !n.Replaced() {
		t.Fatal("Replaced() = false")
	}
}
