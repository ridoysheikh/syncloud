package dns

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// After a recovery on another server, the records the platform made for the
// old address follow it; nothing else changes.
func TestRepointMovesOnlyOurRecords(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com", Record{ID: "other", Type: "A", Name: "legacy.example.com", Content: "198.51.100.1"})
	s := newSvc(t, mem)
	p, err := s.AddProvider(ctx, "cf", "cloudflare", "good")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddZone(ctx, AddZoneInput{Name: "example.com", ProviderID: p.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddZone(ctx, AddZoneInput{Name: "manual.org"}); err != nil {
		t.Fatal(err)
	}
	for name, ip := range map[string]string{"app.example.com": "198.51.100.1", "worker.example.com": "198.51.100.77"} {
		if _, err := s.Point(ctx, "example.com", PointInput{Name: name, Targets: []string{ip}, Owner: Owner{Kind: "service", ID: name}}, false, false); err != nil {
			t.Fatal(err)
		}
	}
	changed, manual, err := s.Repoint(ctx, "198.51.100.1", "203.0.113.50")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(changed, []string{"A app.example.com"}) {
		t.Errorf("changed %v", changed)
	}
	if len(manual) != 1 || !strings.Contains(manual[0], "manual.org") || !strings.Contains(manual[0], "203.0.113.50") {
		t.Errorf("manual %v", manual)
	}
	got := mem.Snapshot()
	for _, want := range []string{"A app.example.com 203.0.113.50", "A legacy.example.com 198.51.100.1", "A worker.example.com 198.51.100.77"} {
		if !slices.Contains(got, want) {
			t.Errorf("records %v lack %q", got, want)
		}
	}
	// Run again, nothing is left to move.
	if changed, _, err = s.Repoint(ctx, "198.51.100.1", "203.0.113.50"); err != nil || len(changed) != 0 {
		t.Errorf("again: %v %v", changed, err)
	}
}
