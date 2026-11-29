package backup

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
)

// A controller that handed the cluster over writes nothing more.
func TestRetiredWritesNothing(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	m, _ := newTestManager(t)
	if err := m.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	retired := false
	m.Retired = func() bool { return retired }
	if _, err := m.RunNow(ctx); err != nil {
		t.Fatal(err)
	}
	before := s.Keys("backups")
	retired = true
	if _, err := m.RunNow(ctx); !errors.Is(err, ErrStandby) {
		t.Errorf("backup: %v", err)
	}
	for name, f := range map[string]func() (string, bool){"standby": m.Standby, "silenced": m.Silenced} {
		if reason, held := f(); !held || !strings.Contains(reason, "new server") {
			t.Errorf("%s: %v %q", name, held, reason)
		}
	}
	if after := s.Keys("backups"); len(after) != len(before) {
		t.Errorf("written: %v -> %v", before, after)
	}
}
