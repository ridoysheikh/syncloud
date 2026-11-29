package gitserver

import (
	"context"
	"errors"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

// An empty server being recovered must not replace its dumps.
func TestHeldDumpsNothing(t *testing.T) {
	m := &Manager{DumpHeld: func() bool { return true }}
	if _, err := m.Dump(context.Background()); !errors.Is(err, backup.ErrRecovering) {
		t.Errorf("%v", err)
	}
}
