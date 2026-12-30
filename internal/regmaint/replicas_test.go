package regmaint

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/events"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/system"
)

// registries is a fake of the agents on three control servers: each starts
// a new registry container when told to, unless it is silent.
type registries struct {
	mu       sync.Mutex
	sys      *system.Manager
	silent   map[string]bool
	readOnly map[string]bool
	starts   int
}

func (f *registries) deliver(node string, msg *agentv1.ConnectResponse) error {
	r := msg.GetRunTask()
	if r == nil || r.Spec.TaskId != registryTask {
		return nil
	}
	f.mu.Lock()
	ro := r.Spec.Env["REGISTRY_STORAGE_MAINTENANCE_READONLY"] != ""
	changed := ro != f.readOnly[node]
	f.readOnly[node] = ro
	silent := f.silent[node]
	if changed {
		f.starts++
	}
	n := f.starts
	f.mu.Unlock()
	if changed && !silent {
		go f.running(node, n)
	}
	return nil
}

func (f *registries) running(node string, n int) {
	f.sys.Hooks().OnTaskStatus(store.Node{ID: node, Name: node}, &agentv1.TaskStatus{
		TaskId: registryTask, State: agentv1.TaskState_TASK_STATE_RUNNING, ContainerId: node + "-" + strings.Repeat("x", n+1),
	})
}

func threeRegistries(t *testing.T) (*Manager, *registries) {
	t.Helper()
	f := &registries{silent: map[string]bool{}, readOnly: map[string]bool{}}
	sys := system.NewManager(nil, events.NewBus(), slog.New(slog.NewTextHandler(io.Discard, nil)), system.Config{
		Node: "ctl-0", Peers: []string{"s1", "s2"}, TraefikToken: "t",
		RegistryS3: &system.RegistryS3{URL: "https://s3.example", Bucket: "images"},
	})
	f.sys, sys.Deliver = sys, f.deliver
	for _, n := range []string{"ctl-0", "s1", "s2"} {
		sys.Hooks().OnConnect(agentgw.Conn{Node: store.Node{ID: n, Name: n}, Hello: &agentv1.Hello{}})
		f.running(n, 0)
	}
	return &Manager{sys: sys}, f
}

func (f *registries) writable() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, n := range []string{"ctl-0", "s1", "s2"} {
		if !f.readOnly[n] {
			out = append(out, n)
		}
	}
	return out
}

// A cleanup that deleted while one registry still took pushes would lose
// images: every registry confirms read-only, or nothing is deleted.
func TestCleanupWaitsForAllRegistries(t *testing.T) {
	m, f := threeRegistries(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.SetReadOnly(ctx, true); err != nil {
		t.Fatalf("all three restart: %v", err)
	}
	if got := f.writable(); got != nil {
		t.Fatalf("still writable: %v", got)
	}

	for name, break_ := range map[string]func(*registries){
		"silent":       func(f *registries) { f.silent["s2"] = true },
		"disconnected": func(f *registries) { f.sys.Hooks().OnDisconnect(store.Node{ID: "s2", Name: "s2"}) },
	} {
		m, f := threeRegistries(t)
		break_(f)
		short, stop := context.WithTimeout(context.Background(), time.Second)
		err := m.SetReadOnly(short, true)
		stop()
		if err == nil || !strings.Contains(err.Error(), "s2") || strings.Contains(err.Error(), "s1") {
			t.Errorf("%s: err %v, want one naming s2 only", name, err)
		}
		// Pushes are not left refused because one server is gone.
		if got := f.writable(); len(got) != 3 {
			t.Errorf("%s: writable after giving up: %v", name, got)
		}
	}
}

// Letting pushes in again does not wait for a server that is gone: a finished
// cleanup or storage change is not a failed one.
func TestWritableAgainWithoutEveryRegistry(t *testing.T) {
	m, f := threeRegistries(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.SetReadOnly(ctx, true); err != nil {
		t.Fatal(err)
	}
	f.sys.Hooks().OnDisconnect(store.Node{ID: "s2", Name: "s2"})
	if err := m.SetReadOnly(ctx, false); err != nil {
		t.Fatalf("writable again: %v", err)
	}
	if got := f.writable(); !slices.Contains(got, "ctl-0") || !slices.Contains(got, "s1") {
		t.Errorf("writable: %v", got)
	}
}
