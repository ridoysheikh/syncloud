package regmaint

import (
	"errors"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

func TestHeldRunsNoCleanup(t *testing.T) {
	m := &Manager{Hold: func(string) bool { return true }}
	if _, err := m.Start("schedule"); !errors.Is(err, backup.ErrRecovering) {
		t.Errorf("%v", err)
	}
}
