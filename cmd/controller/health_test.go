package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// The heartbeat is only sent while the database takes writes, the
// reconcilers work and no restore is under way.
func TestPlatformHealth(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	stalled, restoring := time.Duration(0), false
	healthy := platformHealth(st, func() time.Duration { return stalled }, func() bool { return restoring })
	if err := healthy(ctx); err != nil {
		t.Fatalf("a working controller: %v", err)
	}
	stalled = 6 * time.Minute
	if err := healthy(ctx); err == nil || !strings.Contains(err.Error(), "reconciled") {
		t.Errorf("stuck reconcilers: %v", err)
	}
	stalled, restoring = 0, true
	if err := healthy(ctx); err == nil || !strings.Contains(err.Error(), "restored") {
		t.Errorf("during a restore: %v", err)
	}
	restoring = false
	st.Close()
	if err := healthy(ctx); err == nil || !strings.Contains(err.Error(), "database") {
		t.Errorf("a database that takes no writes: %v", err)
	}
}
