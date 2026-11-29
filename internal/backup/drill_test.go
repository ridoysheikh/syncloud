package backup

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/ctladdr"
	"github.com/ridoysheikh/syncloud/internal/pki"
	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
)

// In a drill nothing is written to the storage: not even the owner marker.
func TestDrillWritesNothing(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	m, _ := newTestManager(t)
	if err := m.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	before := s.Keys("backups")
	m.Drill = func() bool { return true }
	if got, err := m.CheckOwner(ctx); err != nil || got != OwnerUnknown {
		t.Errorf("owner: %q %v", got, err)
	}
	if reason, held := m.Standby(); !held || !strings.Contains(reason, "drill") {
		t.Errorf("standby: %v %q", held, reason)
	}
	if _, err := m.RunNow(ctx); !errors.Is(err, ErrStandby) {
		t.Errorf("backup: %v", err)
	}
	if _, err := m.RekeyAll(ctx); !errors.Is(err, ErrStandby) {
		t.Errorf("rekey: %v", err)
	}
	ca, _ := pki.LoadOrCreateCA(t.TempDir())
	if err := m.PublishAddress(ctx, ctladdr.Address{}, ca.Sign); !errors.Is(err, ErrStandby) {
		t.Errorf("address: %v", err)
	}
	if err := m.SetConfig(ctx, s3Config(s, "other")); !errors.Is(err, ErrStandby) {
		t.Errorf("settings: %v", err)
	}
	if after := s.Keys("backups"); !slices.Equal(before, after) {
		t.Errorf("written: %v -> %v", before, after)
	}
}
