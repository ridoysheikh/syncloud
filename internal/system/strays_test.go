package system

import (
	"io"
	"log/slog"
	"slices"
	"testing"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// After a takeover the old leader's server still runs the control plane's
// containers. They are removed; its edge load balancer and services stay.
func TestSystemTasksLeftOnAFormerLeaderAreRemoved(t *testing.T) {
	m := NewManager(nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), Config{Node: "w-01"})
	var running []*agentv1.TaskStatus
	for _, id := range []string{"sys-traefik", "sys-registry", "sys-git", "sys-edge-traefik", "sys-edge-ports", "svc_1-web-1"} {
		running = append(running, &agentv1.TaskStatus{TaskId: id})
	}
	if got, want := m.strays("ctl-0", running), []string{"sys-traefik", "sys-registry", "sys-git"}; !slices.Equal(got, want) {
		t.Fatalf("removed %v from the former leader, want %v", got, want)
	}
	if got := m.strays("w-01", running); got != nil {
		t.Fatalf("removed %v from the leader", got)
	}
}
