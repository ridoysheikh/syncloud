package backup

import (
	"context"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
)

// Backups made before the loss are not removed until the recovery is done.
func TestPruneHeldDuringRecovery(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	m, _ := newTestManager(t)
	cfg := s3Config(s, "prod")
	cfg.Retain, cfg.RetainDays = 1, -1
	if err := m.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RunNow(ctx); err != nil {
		t.Fatal(err)
	}
	var bundles []byte
	for _, k := range s.Keys("backups") {
		if b, _ := s.Get("backups", k); len(b) > len(bundles) {
			bundles = b
		}
	}
	s.Put("backups", "prod/syncloud-20200101T000000Z.synbak", bundles, time.Now().Add(-48*time.Hour))
	count := func() int {
		l, err := m.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(l)
	}
	held := true
	m.HoldPrune = func() bool { return held }
	time.Sleep(1100 * time.Millisecond) // another name
	if _, err := m.RunNow(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 3 {
		t.Errorf("while recovering: %d backups", n)
	}
	held = false
	time.Sleep(1100 * time.Millisecond)
	if _, err := m.RunNow(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Errorf("afterwards: %d backups", n)
	}
}
