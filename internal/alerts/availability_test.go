package alerts

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

type availabilityRig struct {
	m     *Manager
	t     *testing.T
	now   time.Time
	risks []Risk
	err   error
	seen  int
}

func newAvailabilityRig(t *testing.T, risks ...Risk) *availabilityRig {
	t.Helper()
	m, _ := newTestManager(t)
	r := &availabilityRig{m: m, t: t, now: time.Unix(100_000, 0), risks: risks}
	m.now = func() time.Time { return r.now }
	m.Sources.Availability = func(context.Context) ([]Risk, error) { return r.risks, r.err }
	if _, err := m.PutRule(context.Background(), Rule{Name: "Availability at risk", Type: "availability", Severity: "warning", Enabled: true, ForSeconds: 600}); err != nil {
		t.Fatal(err)
	}
	return r
}

// run evaluates every minute for d and returns the new notifications, as
// "kind label".
func (r *availabilityRig) run(d time.Duration) []string {
	r.t.Helper()
	ctx := context.Background()
	for end := r.now.Add(d); r.now.Before(end); r.now = r.now.Add(time.Minute) {
		r.m.Evaluate(ctx)
	}
	events, err := r.m.st.ListAlertEvents(ctx, 100, "")
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, e := range events[:len(events)-r.seen] {
		out = append(out, e.Kind+" "+e.Label)
	}
	r.seen = len(events)
	slices.Sort(out)
	return out
}

func (r *availabilityRig) active() []string {
	r.t.Helper()
	states, err := r.m.Active(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, s := range states {
		out = append(out, s.State+" "+s.Label)
	}
	slices.Sort(out)
	return out
}

func risk(name string) Risk {
	return Risk{Key: "service-one-task:shop/production/" + name, Label: name + " runs one task", Message: "Run at least 2 tasks."}
}

func TestFirstRunIsOneMessage(t *testing.T) {
	r := newAvailabilityRig(t, risk("web"), risk("api"))
	if got := r.run(9 * time.Minute); len(got) != 0 {
		t.Fatalf("at once: %v", got)
	}
	got := r.run(5 * time.Minute)
	if !slices.Equal(got, []string{"event 2 weak points"}) {
		t.Fatalf("summary: %v", got)
	}
	events, _ := r.m.st.ListAlertEvents(context.Background(), 1, "")
	if msg := events[0].Message; !strings.Contains(msg, "web runs one task") || !strings.Contains(msg, "api runs one task") {
		t.Errorf("message: %q", msg)
	}
	if got := r.run(time.Hour); len(got) != 0 {
		t.Fatalf("afterwards: %v", got)
	}
	if got := r.active(); !slices.Equal(got, []string{"firing api runs one task", "firing web runs one task"}) {
		t.Fatalf("active: %v", got)
	}
	r.risks = r.risks[1:]
	if got := r.run(2 * time.Minute); !slices.Equal(got, []string{"resolved web runs one task"}) {
		t.Fatalf("fixed: %v", got)
	}
}

func TestShortLivedFindingIsQuiet(t *testing.T) {
	r := newAvailabilityRig(t)
	if got := r.run(15 * time.Minute); len(got) != 0 {
		t.Fatalf("a sound cluster: %v", got)
	}
	r.risks = []Risk{risk("web")}
	got := r.run(8 * time.Minute)
	r.risks = nil
	if got = append(got, r.run(time.Hour)...); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestFixedFindingResolves(t *testing.T) {
	r := newAvailabilityRig(t)
	r.run(15 * time.Minute)
	r.risks = []Risk{risk("web")}
	if got := r.run(15 * time.Minute); !slices.Equal(got, []string{"firing web runs one task"}) {
		t.Fatalf("got %v", got)
	}
	r.risks = nil
	if got := r.run(2 * time.Minute); !slices.Equal(got, []string{"resolved web runs one task"}) {
		t.Fatalf("got %v", got)
	}
}

func TestAcceptedRiskIsQuiet(t *testing.T) {
	accepted := risk("api")
	accepted.Accepted = true
	r := newAvailabilityRig(t, risk("web"), accepted)
	if got := r.run(15 * time.Minute); !slices.Equal(got, []string{"event 1 weak point"}) {
		t.Fatalf("the summary leaves the accepted one out: %v", got)
	}
	r.risks[0].Accepted = true
	if got := r.run(time.Hour); len(got) != 0 {
		t.Fatalf("after accepting: %v", got)
	}
	if got := r.active(); len(got) != 0 {
		t.Fatalf("still active: %v", got)
	}
	r.risks[0].Accepted = false
	if got := r.run(15 * time.Minute); !slices.Equal(got, []string{"firing web runs one task"}) {
		t.Fatalf("after taking it back: %v", got)
	}
}

// When the cluster cannot be looked at, nothing counts as fixed.
func TestUnknownRiskIsNotResolved(t *testing.T) {
	r := newAvailabilityRig(t)
	r.run(15 * time.Minute)
	r.risks = []Risk{risk("web")}
	r.run(15 * time.Minute)
	r.risks, r.err = nil, errors.New("the database is busy")
	if got := r.run(10 * time.Minute); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}
