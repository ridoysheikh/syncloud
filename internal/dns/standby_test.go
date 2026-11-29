package dns

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

// A controller on standby changes no DNS record; it can still read them.
func TestStandbyChangesNoRecords(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com")
	s := newSvc(t, mem)
	p, err := s.AddProvider(ctx, "cf", "cloudflare", "good")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddZone(ctx, AddZoneInput{Name: "example.com", ProviderID: p.ID}); err != nil {
		t.Fatal(err)
	}
	before := mem.Snapshot()
	s.Standby = func() (string, bool) { return "replaced", true }
	_, err = s.Point(ctx, "example.com", PointInput{Name: "app.example.com", Targets: []string{"203.0.113.9"}}, false, false)
	if !errors.Is(err, backup.ErrStandby) {
		t.Errorf("point: %v", err)
	}
	if _, err := s.Point(ctx, "example.com", PointInput{Name: "app.example.com", Targets: []string{"203.0.113.9"}}, true, false); err != nil {
		t.Errorf("planning reads only: %v", err)
	}
	if after := mem.Snapshot(); !slices.Equal(before, after) {
		t.Errorf("records changed: %v -> %v", before, after)
	}
}
