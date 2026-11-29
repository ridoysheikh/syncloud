package regmaint

import (
	"errors"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

// A controller on standby deletes nothing from the registry's storage.
func TestStandbyRunsNoCleanup(t *testing.T) {
	m := &Manager{Standby: func() (string, bool) { return "replaced", true }}
	if _, err := m.Start("schedule"); !errors.Is(err, backup.ErrStandby) {
		t.Errorf("%v", err)
	}
}
