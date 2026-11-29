package builds

import (
	"context"
	"testing"
)

// Held by a recovery, it does nothing.
func TestHeld(t *testing.T) {
	m := &Manager{Hold: func(string) bool { return true }}
	m.poll(context.Background()) // looks for no new commit
}
