package readiness

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// An accepted risk stays quiet until it becomes worse, across restarts.
func TestAcceptedUntilWorse(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	accepted := func(a *Acceptances, key, severity string) bool {
		t.Helper()
		out, err := a.Mark(ctx, []Finding{{Key: key, Severity: severity}})
		if err != nil {
			t.Fatal(err)
		}
		return out[0].Accepted
	}
	a := NewAcceptances(st)
	if accepted(a, "no-room", Degraded) {
		t.Fatal("accepted before anybody did")
	}
	if err := a.Accept(ctx, Finding{Key: "no-room", Severity: Degraded, Action: "node:ListNodes", Resource: anything}, "usr_1"); err != nil {
		t.Fatal(err)
	}
	// Another of the same store sees it: it is kept, not remembered.
	b := NewAcceptances(st)
	if !accepted(b, "no-room", Degraded) || !accepted(b, "no-room", Advice) {
		t.Error("the accepted risk is not quiet")
	}
	if accepted(b, "no-room", Outage) {
		t.Error("it got worse and is still quiet")
	}
	if accepted(b, "no-standby", Degraded) {
		t.Error("accepting one silenced another")
	}
	got, ok, err := b.Get(ctx, "no-room")
	if err != nil || !ok || got.By != "usr_1" || got.Resource != anything || got.Action != "node:ListNodes" || got.At.IsZero() {
		t.Errorf("kept: %+v %v %v", got, ok, err)
	}
	if err := b.Undo(ctx, "no-room"); err != nil {
		t.Fatal(err)
	}
	if accepted(a, "no-room", Degraded) {
		t.Error("still accepted after stopping")
	}
}

// An acceptance ends with its finding: the same weakness coming back later,
// or another database under the old name, is news again.
func TestAcceptanceEndsWithItsFinding(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := NewAcceptances(st)
	f := Finding{Key: "db:shop/production/orders", Severity: Degraded}
	if err := a.Accept(ctx, f, "usr_1"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	check := func(at time.Duration, found []Finding, want bool) {
		t.Helper()
		if err := a.Seen(ctx, found, start.Add(at)); err != nil {
			t.Fatal(err)
		}
		if _, got, err := a.Get(ctx, f.Key); err != nil || got != want {
			t.Fatalf("after %s: accepted %v (err %v), want %v", at, got, err, want)
		}
	}
	there := []Finding{f}
	check(0, there, true)
	check(time.Minute, nil, true)      // gone for a moment
	check(10*time.Minute, there, true) // and back: the hour starts again
	check(2*time.Hour, nil, true)
	check(2*time.Hour+59*time.Minute, nil, true)
	check(3*time.Hour+time.Minute, nil, false)
}
