package gitserver

import (
	"context"
	"errors"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

// A controller on standby dumps nothing (which also removes old dumps).
func TestStandbyDumpsNothing(t *testing.T) {
	m := &Manager{Standby: func() (string, bool) { return "replaced", true }}
	if _, err := m.Dump(context.Background()); !errors.Is(err, backup.ErrStandby) {
		t.Errorf("%v", err)
	}
}
