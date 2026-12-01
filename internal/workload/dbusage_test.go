package workload

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Database members take only what they reserve out of a node: shared ones
// count by what the node really uses, plus those still starting.
func TestDatabaseUsageInPlacement(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus()
	reg := nodes.NewRegistry(st, bus, log)
	reg.Added(store.Node{ID: "n1", Name: "w1", Status: store.NodeReady, StatusAt: time.Now(), Schedulable: true})
	reg.Connected(ctx, "n1", nodes.Info{CPUCores: 4, MemoryBytes: 8 << 30, DockerVersion: "29"})
	reg.Heartbeat(ctx, "n1", nodes.Metrics{MemoryUsedBytes: 1 << 30, MemoryTotalBytes: 8 << 30})
	m := NewManager(st, nil, reg, nil, bus, log)
	free := 8192*9/10 - 1024 // allocatable less what is in use

	for name, c := range map[string]struct {
		usage Usage
		free  int
	}{
		"shared members that are idle":  {Usage{Expected: 6144, Count: 12}, free},
		"reserved members":              {Usage{Reserved: 6144, Expected: 6144, Count: 12}, 8192*9/10 - 6144},
		"shared members still starting": {Usage{Expected: 6144, Starting: 2048, Count: 12}, free - 2048},
	} {
		m.ExtraUsage = func(context.Context) map[string]Usage { return map[string]Usage{"n1": c.usage} }
		if got := m.FreeMemory(ctx)["n1"]; got != c.free {
			t.Errorf("%s: free %d MiB, want %d", name, got, c.free)
		}
		fits := Spec{Resources: Resources{CPU: 0.1, Memory: c.free}}
		if node, why := m.PlaceSpec(ctx, fits); node != "n1" {
			t.Errorf("%s: %d MiB does not fit: %s", name, c.free, why)
		}
		fits.Resources.Memory++
		if node, _ := m.PlaceSpec(ctx, fits); node != "" {
			t.Errorf("%s: %d MiB fits", name, fits.Resources.Memory)
		}
	}
}
