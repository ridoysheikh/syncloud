package geodns

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

// lbs is a set of load balancers that answer or not.
type lbs struct {
	down map[netip.Addr]bool
	now  time.Time
	c    *Checker
}

var (
	lbA = netip.MustParseAddr("192.0.2.1")
	lbB = netip.MustParseAddr("192.0.2.2")
)

func newLBs() *lbs {
	f := &lbs{down: map[netip.Addr]bool{}, now: time.Unix(1_800_000_000, 0)}
	f.c = &Checker{
		Now: func() time.Time { return f.now },
		Probe: func(_ context.Context, ip netip.Addr) error {
			if f.down[ip] {
				return errors.New("connection refused")
			}
			return nil
		},
	}
	return f
}

func (f *lbs) round() {
	f.now = f.now.Add(CheckEvery)
	f.c.Round(context.Background(), []netip.Addr{lbA, lbB})
}

func TestThreeFailures(t *testing.T) {
	f := newLBs()
	f.round()
	f.down[lbA] = true
	for i := 1; i <= 2; i++ {
		f.round()
		if !f.c.Healthy(lbA) {
			t.Fatalf("down after %d failures", i)
		}
	}
	f.round()
	if f.c.Healthy(lbA) || !f.c.Healthy(lbB) {
		t.Fatal("not down after three failures")
	}
	// One that failed twice and then answered starts over.
	f = newLBs()
	for i := range 12 {
		f.down[lbA] = i%3 != 2
		f.round()
	}
	if !f.c.Healthy(lbA) {
		t.Fatal("failures that are not in a row took it out")
	}
}

func TestOwnOutageChangesNothing(t *testing.T) {
	f := newLBs()
	f.down[lbB] = true
	for range 3 {
		f.round()
	}
	// This name server is cut off: everything fails. It keeps what it knew.
	f.down[lbA] = true
	for range 10 {
		f.round()
	}
	if !f.c.Healthy(lbA) || f.c.Healthy(lbB) {
		t.Fatalf("an outage of the tester changed the result: a %v b %v", f.c.Healthy(lbA), f.c.Healthy(lbB))
	}
}

func TestReturnsAfterThirtySeconds(t *testing.T) {
	f := newLBs()
	f.down[lbA] = true
	for range 3 {
		f.round()
	}
	f.down[lbA] = false
	f.round() // answering again from here
	since := f.now
	for f.now.Sub(since) < 30*time.Second-CheckEvery {
		f.round()
		if f.c.Healthy(lbA) {
			t.Fatalf("back after %s", f.now.Sub(since))
		}
	}
	f.round()
	if !f.c.Healthy(lbA) {
		t.Fatalf("not back after %s", f.now.Sub(since))
	}
}
