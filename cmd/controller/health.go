package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// stuckAfter is how long a service may wait for its reconcile before the
// reconcilers count as stopped.
const stuckAfter = 5 * time.Minute

// platformHealth says why the platform is not working, for the heartbeat:
// whoever watches must hear nothing then.
func platformHealth(st *store.Store, stalled func() time.Duration, restoring func() bool) func(context.Context) error {
	return func(ctx context.Context) error {
		if restoring() {
			return errors.New("the cluster is being restored")
		}
		if d := stalled(); d > stuckAfter {
			return fmt.Errorf("services have not been reconciled for %s", d.Round(time.Second))
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := st.SetSetting(ctx, "heartbeat.checked", time.Now().UTC().Format(time.RFC3339)); err != nil {
			return fmt.Errorf("the database takes no writes: %w", err)
		}
		return nil
	}
}
