package agent

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// agentLog collects what the agent says.
type agentLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *agentLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *agentLog) accepted() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.text.String(), `msg="connected to controller"`)
}

// An agent remembers the newest leader it has seen and refuses an older one.
func TestAgentRefusesLowerEpoch(t *testing.T) {
	c := startCluster(t)
	var epoch atomic.Uint64
	var standby atomic.Bool
	var asked atomic.Int32
	c.gateway.SetLeadership(func() (uint64, bool) {
		asked.Add(1)
		return epoch.Load(), !standby.Load()
	})
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Join(ctx, dir, c.apiURL, c.joinToken(t, true), "w-01", "")
	if err != nil {
		t.Fatal(err)
	}
	engine := fakeEngine(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("[]")) })

	said := &agentLog{}
	run := func() (stop func()) {
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = RunWith(runCtx, dir, engine, slog.New(slog.NewTextHandler(said, nil)), Options{})
		}()
		return func() { cancel(); <-done }
	}
	online := func() bool {
		v, ok := c.registry.Get(st.NodeID)
		return ok && v.Status == store.NodeReady
	}
	saved := func() uint64 {
		state, _, _, err := loadState(dir)
		if err != nil {
			t.Fatal(err)
		}
		return state.Epoch
	}

	epoch.Store(7)
	stop := run()
	waitFor(t, "the agent to connect", func() bool { return saved() == 7 })
	stop()

	for name, older := range map[string]func(){
		"an older leader": func() { epoch.Store(6); standby.Store(false) },
		"a standby":       func() { epoch.Store(9); standby.Store(true) },
	} {
		older()
		before, taken := asked.Load(), said.accepted()
		stop = run()
		waitFor(t, "the agent to try "+name, func() bool { return asked.Load() >= before+2 })
		// It was answered twice and stayed away both times.
		time.Sleep(200 * time.Millisecond)
		stop()
		if said.accepted() != taken || saved() != 7 {
			t.Fatalf("%s was accepted (saved epoch %d)", name, saved())
		}
	}

	epoch.Store(8)
	standby.Store(false)
	stop = run()
	defer stop()
	waitFor(t, "the newer leader", func() bool { return saved() == 8 && online() })
}
