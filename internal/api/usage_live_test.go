package api

import (
	"io"
	"log/slog"
	"testing"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/metrics"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Usage per project includes what each resource transfers, databases too.
func TestProjectUsageIncludesNetworkAndDisk(t *testing.T) {
	ms := metrics.New("", slog.New(slog.NewTextHandler(io.Discard, nil)))
	e := newEnv(t, func(o *Options) { o.Metrics = ms })
	e.setupRoot(t)
	if err := e.st.CreateDatabase(t.Context(), store.Database{ID: "db_1", Name: "orders", Engine: "postgres", Version: "18",
		Spec: "{}", State: "{}", Network: "{}", Secrets: []byte("x"), CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for i, at := range []int64{10_000, 20_000} {
		n := uint64(i)
		ms.Add("w1", []*agentv1.TaskMetrics{{TaskId: "dbm_1", ServiceId: "db_1", AtUnixMs: at, CpuPercent: 50, MemoryBytes: 1 << 20,
			NetRxBytes: n * 10_000, NetTxBytes: n * 20_000, BlockReadBytes: n * 30_000, BlockWriteBytes: n * 40_000}})
	}
	resp, body := e.do(t, "GET", "/api/v1/usage/projects", nil, nil)
	items, _ := body["items"].([]any)
	if resp.StatusCode != 200 || len(items) != 1 {
		t.Fatalf("%d %v", resp.StatusCode, body)
	}
	got := items[0].(map[string]any)
	for k, want := range map[string]float64{"cpu": 0.5, "netInBytesPerSec": 1000, "netOutBytesPerSec": 2000,
		"diskReadBytesPerSec": 3000, "diskWriteBytesPerSec": 4000, "connections": 0, "queriesPerSec": 0} {
		if got[k] != want {
			t.Errorf("%s = %v, want %v", k, got[k], want)
		}
	}
}
