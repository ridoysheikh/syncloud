package dns

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/lbhealth"
)

const (
	lb1 = "203.0.113.1"
	lb2 = "203.0.113.2"
	lb6 = "2001:db8::1"
)

// followSvc is a service with example.com connected and these balancers.
func followSvc(t *testing.T, mem *Mem, addrs *[]string) *Service {
	t.Helper()
	ctx := context.Background()
	s := newSvc(t, mem)
	p, err := s.AddProvider(ctx, "cf", "cloudflare", "good")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddZone(ctx, AddZoneInput{Name: "example.com", ProviderID: p.ID}); err != nil {
		t.Fatal(err)
	}
	s.Balancers = func(context.Context, string) []string { return *addrs }
	return s
}

// health says which of the balancers are down.
func health(all []string, down ...string) []lbhealth.State {
	var out []lbhealth.State
	for _, a := range all {
		out = append(out, lbhealth.State{IP: netip.MustParseAddr(a), Healthy: !slices.Contains(down, a)})
	}
	return out
}

func follow(t *testing.T, s *Service) {
	t.Helper()
	if err := s.Follow(context.Background(), "example.com", PointInput{Name: "app"}); err != nil {
		t.Fatal(err)
	}
}

// holds compares the zone's contents, in any order.
func holds(t *testing.T, mem *Mem, want ...string) {
	t.Helper()
	got := mem.Snapshot()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("records:\n got %v\nwant %v", got, want)
	}
}

func a(ip string) string    { return "A app.example.com " + ip }
func aaaa(ip string) string { return "AAAA app.example.com " + ip }

func TestDeadAddressLeaves(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com")
	all := []string{lb1, lb2, lb6}
	s := followSvc(t, mem, &all)
	follow(t, s)
	holds(t, mem, a(lb1), a(lb2), aaaa(lb6))
	recs, _ := mem.Records(ctx, "")
	for _, r := range recs {
		if r.TTL != 60 {
			t.Fatalf("TTL of a name that follows: %+v", r)
		}
	}
	// The only IPv6 address dies too: its record leaves, not just the A.
	if err := s.SyncHealth(ctx, health(all, lb2, lb6)); err != nil {
		t.Fatal(err)
	}
	holds(t, mem, a(lb1))
}

func TestRecoveredAddressReturns(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com")
	all := []string{lb1, lb2}
	s := followSvc(t, mem, &all)
	follow(t, s)
	if err := s.SyncHealth(ctx, health(all, lb2)); err != nil {
		t.Fatal(err)
	}
	holds(t, mem, a(lb1))
	if err := s.SyncHealth(ctx, health(all)); err != nil {
		t.Fatal(err)
	}
	holds(t, mem, a(lb1), a(lb2))
}

func TestLastAddressStays(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com")
	all := []string{lb1, lb2}
	s := followSvc(t, mem, &all)
	follow(t, s)
	if err := s.SyncHealth(ctx, health(all, lb1, lb2)); err != nil {
		t.Fatal(err)
	}
	holds(t, mem, a(lb1), a(lb2))
}

func TestForeignRecordUntouched(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com", Record{Type: "A", Name: "app.example.com", Content: lb2})
	all := []string{lb1, lb2}
	s := followSvc(t, mem, &all)
	follow(t, s)
	if err := s.SyncHealth(ctx, health(all, lb2)); err != nil {
		t.Fatal(err)
	}
	holds(t, mem, a(lb1), a(lb2))
	views, err := s.Following(ctx, "example.com")
	if err != nil || len(views) != 1 {
		t.Fatalf("%+v %v", views, err)
	}
	v := views[0]
	if !slices.Equal(v.Out, []string{lb2}) || !slices.Equal(v.ByHand, []string{lb2}) {
		t.Fatalf("the record made by hand is shown with the address: %+v", v)
	}
}

func TestProviderErrorRetriesAndAlertsOnce(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com")
	all := []string{lb1, lb2}
	s := followSvc(t, mem, &all)
	follow(t, s)
	mem.Fail["delete"] = errors.New("401 unauthorised")
	for range 3 {
		if err := s.SyncHealth(ctx, health(all, lb2)); err == nil {
			t.Fatal("the provider refused")
		}
	}
	p := s.FollowProblems()
	if len(p) != 1 || p[0].Name != "app.example.com" || !strings.Contains(p[0].Error, "401") {
		t.Fatalf("one problem per name: %+v", p)
	}
	delete(mem.Fail, "delete")
	s.Retry(ctx)
	holds(t, mem, a(lb1))
	if p := s.FollowProblems(); len(p) != 0 {
		t.Fatalf("closed once it worked: %+v", p)
	}
}

// A provider that fails half way must not leave a name without records.
func TestNameIsNeverEmpty(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com")
	all := []string{lb1, lb2}
	s := followSvc(t, mem, &all)
	follow(t, s)
	if err := s.SyncHealth(ctx, health(all, lb2)); err != nil {
		t.Fatal(err)
	}
	mem.Fail["create"] = errors.New("429 slow down")
	if err := s.SyncHealth(ctx, health(all, lb1)); err == nil {
		t.Fatal("the provider refused")
	}
	holds(t, mem, a(lb1))
}

func TestFollowTakesOverAPointedName(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com")
	all := []string{lb1, lb2}
	s := followSvc(t, mem, &all)
	if _, err := s.Point(ctx, "example.com", PointInput{Name: "app", Targets: all, Owner: Owner{Kind: "point", ID: "app.example.com"}}, false, false); err != nil {
		t.Fatal(err)
	}
	follow(t, s)
	recs, _ := mem.Records(ctx, "")
	if len(recs) != 2 || recs[0].TTL != 60 || recs[1].TTL != 60 {
		t.Fatalf("the automatic TTL becomes 60 s: %+v", recs)
	}
	if err := s.SyncHealth(ctx, health(all, lb2)); err != nil {
		t.Fatal(err)
	}
	holds(t, mem, a(lb1))
}

func TestProxiedFollowSettles(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com")
	all := []string{lb1, lb2}
	s := followSvc(t, mem, &all)
	on := true
	if err := s.Follow(ctx, "example.com", PointInput{Name: "app", Proxied: &on}); err != nil {
		t.Fatal(err)
	}
	before := len(mem.Calls)
	if err := s.SyncHealth(ctx, health(all)); err != nil {
		t.Fatal(err)
	}
	if len(mem.Calls) != before {
		t.Fatalf("nothing changed, nothing is written: %v", mem.Calls[before:])
	}
}

func TestFollowNeedsAProviderAndAFreeName(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com", Record{Type: "CNAME", Name: "app.example.com", Content: "elsewhere.net"})
	all := []string{lb1}
	s := followSvc(t, mem, &all)
	if err := s.Follow(ctx, "example.com", PointInput{Name: "app"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a CNAME made by hand is in the way: %v", err)
	}
	if _, err := s.AddZone(ctx, AddZoneInput{Name: "manual.org"}); err != nil {
		t.Fatal(err)
	}
	err := s.Follow(ctx, "manual.org", PointInput{Name: "app"})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "cannot switch by itself") {
		t.Fatal(err)
	}
	if views, _ := s.Following(ctx, ""); len(views) != 0 {
		t.Fatalf("a refused name is not stored: %+v", views)
	}
}

func TestUnfollowStops(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com")
	all := []string{lb1, lb2}
	s := followSvc(t, mem, &all)
	follow(t, s)
	if err := s.Unfollow(ctx, "example.com", "app"); err != nil {
		t.Fatal(err)
	}
	if err := s.SyncHealth(ctx, health(all, lb2)); err != nil {
		t.Fatal(err)
	}
	holds(t, mem, a(lb1), a(lb2))
	if err := s.Unfollow(ctx, "example.com", "app"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	follow(t, s)
	if err := s.RemoveZone(ctx, "example.com"); err != nil {
		t.Fatal(err)
	}
	if views, _ := s.Following(ctx, ""); len(views) != 0 {
		t.Fatalf("a removed domain follows nothing: %+v", views)
	}
}

// A standby controller changes nothing outside the cluster (Phase 29c).
func TestStandbyFollowsNothing(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com")
	all := []string{lb1, lb2}
	s := followSvc(t, mem, &all)
	follow(t, s)
	s.Standby = func() (string, bool) { return "other", true }
	if err := s.SyncHealth(ctx, health(all, lb2)); err != nil {
		t.Fatal(err)
	}
	holds(t, mem, a(lb1), a(lb2))
}

// A recovery or a planned move holds what acts on the outside world.
func TestHeldNamesDoNotFollow(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com")
	all := []string{lb1, lb2}
	s := followSvc(t, mem, &all)
	follow(t, s)
	held := true
	s.Hold = func() bool { return held }
	if err := s.SyncHealth(ctx, health(all, lb2)); err != nil {
		t.Fatal(err)
	}
	holds(t, mem, a(lb1), a(lb2))
	held = false
	if err := s.Retry(ctx); err != nil {
		t.Fatal(err)
	}
	holds(t, mem, a(lb1))
}

// Only Cloudflare has a proxy: asking for it elsewhere must not leave a
// name that is "updated" on every check.
func TestProxiedIsCloudflareOnly(t *testing.T) {
	ctx := context.Background()
	mem := NewMem("example.com")
	s := newSvc(t, mem)
	p, err := s.AddProvider(ctx, "hz", "hetzner", "good")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddZone(ctx, AddZoneInput{Name: "example.com", ProviderID: p.ID}); err != nil {
		t.Fatal(err)
	}
	z, err := s.Zone(ctx, "example.com")
	if err != nil || z.ProviderType != "hetzner" {
		t.Fatalf("%+v %v", z, err)
	}
	s.Balancers = func(context.Context, string) []string { return []string{lb1} }
	on := true
	if err := s.Follow(ctx, "example.com", PointInput{Name: "app", Proxied: &on}); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.Following(ctx, ""); len(v) != 1 || v[0].Proxied != nil {
		t.Fatalf("%+v", v)
	}
	res, err := s.Point(ctx, "example.com", PointInput{Name: "shop", Targets: []string{lb1}, Proxied: &on}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Plan.Steps[0].Record.Proxied {
		t.Fatalf("proxied at Hetzner: %+v", res.Plan.Steps[0])
	}
}
