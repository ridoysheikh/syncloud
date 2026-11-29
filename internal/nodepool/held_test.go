package nodepool

import (
	"context"
	"testing"
)

// Held by a recovery, it does nothing.
func TestHeld(t *testing.T) {
	m := &Manager{Hold: func(string) bool { return true }}
	m.tick(context.Background()) // adds and removes no server
}
