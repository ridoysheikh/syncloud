package builds

import (
	"context"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/gitconn"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// In a drill no queued build starts and nothing is said to a Git host.
func TestDrillBuildsNothing(t *testing.T) {
	m := &Manager{Hold: func(string) bool { return true }, Connections: &gitconn.Manager{}}
	m.startQueued(context.Background())
	m.report(store.Build{SHA: "0123456789012345678901234567890123456789"}, "pending", "x")
	if m.statuses != nil {
		t.Error("a status was queued for the Git host")
	}
}
