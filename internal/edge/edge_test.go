package edge

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/agent/edgecache"
	"github.com/ridoysheikh/syncloud/internal/agent/spechash"
	"github.com/ridoysheikh/syncloud/internal/agentgw"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Switching an edge to a new command restarts its Traefik, so only one serving
// edge is switched at a time, and the next waits until that one answers again.
func TestEdgesChangeOneAtATime(t *testing.T) {
	ctx := context.Background()
	edges := []nodes.View{{ID: "node_w1", Name: "w1"}, {ID: "node_w2", Name: "w2"}}
	m := New(nil, nil, nil, nil, Config{Image: "traefik:v3", ControllerURL: func() string { return "http://10.90.0.1:7070" },
		Edges: func() []nodes.View { return edges }}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.meshIP = func(context.Context, string) string { return "10.90.0.9" }
	var sent []string // "node:cached" per edge Traefik sent
	m.send = func(id string, msg *agentv1.ConnectResponse) error {
		node := strings.TrimPrefix(id, "node_")
		s := msg.GetRunTask().GetSpec()
		if s.GetTaskId() == TaskID {
			via := "direct"
			if strings.Contains(strings.Join(s.GetCommand(), " "), "--providers.http.endpoint=http://"+edgecache.Addr+"/internal/traefik/config?edge=") {
				via = "cached"
			}
			sent = append(sent, node+":"+via)
		}
		return nil
	}
	connect := func(v nodes.View, running string, features ...string) {
		m.Hooks().OnConnect(agentgw.Conn{Node: store.Node{ID: v.ID, Name: v.Name},
			Hello: &agentv1.Hello{Features: features, Tasks: []*agentv1.TaskStatus{{TaskId: TaskID, SpecHash: running}}}})
	}
	status := func(v nodes.View, s *agentv1.TaskSpec) {
		m.Hooks().OnTaskStatus(store.Node{ID: v.ID, Name: v.Name}, &agentv1.TaskStatus{TaskId: TaskID, State: agentv1.TaskState_TASK_STATE_RUNNING, SpecHash: spechash.Of(s)})
	}
	want := func(step string, w ...string) {
		t.Helper()
		if !slices.Equal(sent, w) {
			t.Fatalf("%s: sent %q, want %q", step, sent, w)
		}
		sent = nil
	}
	applyAll := func() {
		for _, v := range edges {
			m.apply(ctx, v.ID, v.Name)
		}
	}

	// Both run the old command (an agent without the cache).
	old := spechash.Of(m.Spec("w1", "10.90.0.9"))
	oldW2 := spechash.Of(m.Spec("w2", "10.90.0.9"))
	connect(edges[0], old)
	connect(edges[1], oldW2)
	want("old agents", "w1:direct", "w2:direct")

	// Both agents are upgraded: w1 switches, w2 waits.
	connect(edges[0], old, edgecache.Feature)
	connect(edges[1], oldW2, edgecache.Feature)
	want("upgrade", "w1:cached")
	applyAll()
	want("while w1 restarts", "w1:cached")

	// The old container still answers: that is not enough.
	m.settle("node_w1", true)
	applyAll()
	want("old container answers", "w1:cached")

	// The new one runs but does not answer: w2 keeps waiting.
	status(edges[0], m.Spec("w1", "10.90.0.9"))
	m.settle("node_w1", false)
	applyAll()
	want("new container not answering", "w1:cached")

	m.settle("node_w1", true)
	applyAll()
	want("w1 is back", "w1:cached", "w2:cached")
}

// An edge that was not serving anyway holds nothing up.
func TestBrokenEdgeDoesNotBlockTheOthers(t *testing.T) {
	edges := []nodes.View{{ID: "node_w1", Name: "w1"}, {ID: "node_w2", Name: "w2"}}
	m := New(nil, nil, nil, nil, Config{Image: "traefik:v3", ControllerURL: func() string { return "http://10.90.0.1:7070" },
		Edges: func() []nodes.View { return edges }}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.meshIP = func(context.Context, string) string { return "10.90.0.9" }
	var sent []string
	m.send = func(node string, msg *agentv1.ConnectResponse) error { sent = append(sent, node); return nil }
	for _, v := range edges {
		m.Hooks().OnConnect(agentgw.Conn{Node: store.Node{ID: v.ID, Name: v.Name},
			Hello: &agentv1.Hello{Tasks: []*agentv1.TaskStatus{{TaskId: TaskID, SpecHash: spechash.Of(m.Spec(v.Name, "10.90.0.9"))}}}})
		m.settle(v.ID, false) // neither answers
	}
	sent = nil
	m.cfg.Image = "traefik:v4"
	for _, v := range edges {
		m.apply(context.Background(), v.ID, v.Name)
	}
	if !slices.Equal(sent, []string{"node_w1", "node_w2"}) {
		t.Errorf("sent %q", sent)
	}
}
