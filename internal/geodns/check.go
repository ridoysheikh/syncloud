package geodns

import (
	"context"
	"net/netip"
	"slices"
	"sync"
	"time"
)

const (
	// CheckEvery is the time between two rounds of tests.
	CheckEvery = 3 * time.Second
	// downAfter failures in a row take a load balancer out of the answers;
	// upAfter without one brings it back.
	downAfter    = 3
	upAfter      = 30 * time.Second
	probeTimeout = 2 * time.Second
)

// Checker tests the load balancers from this name server, so switching works
// without the controller.
type Checker struct {
	Probe func(ctx context.Context, ip netip.Addr) error
	Now   func() time.Time

	mu    sync.Mutex
	state map[netip.Addr]*checked
}

type checked struct {
	failed int
	down   bool
	since  time.Time // answering since, while down
}

// Healthy reports whether ip may be answered with; one never tested may.
func (c *Checker) Healthy(ip netip.Addr) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.state[ip]
	return s == nil || !s.down
}

// Round tests every address once.
func (c *Checker) Round(ctx context.Context, targets []netip.Addr) {
	failed := make([]bool, len(targets))
	var wg sync.WaitGroup
	for i, ip := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ctx, probeTimeout)
			defer cancel()
			failed[i] = c.Probe(ctx, ip) != nil
		}()
	}
	wg.Wait()
	// Nothing at all answering means this server is the one cut off.
	if ctx.Err() != nil || len(targets) > 1 && !slices.Contains(failed, false) {
		return
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	next := make(map[netip.Addr]*checked, len(targets))
	for i, ip := range targets {
		s := c.state[ip]
		if s == nil {
			s = &checked{}
		}
		next[ip] = s
		switch {
		case failed[i]:
			s.failed, s.since = s.failed+1, time.Time{}
			s.down = s.down || s.failed >= downAfter
		case !s.down:
			s.failed = 0
		case s.since.IsZero():
			s.failed, s.since = 0, now()
		case now().Sub(s.since) >= upAfter:
			s.down, s.since = false, time.Time{}
		}
	}
	c.state = next
}

// Run tests what targets returns until ctx ends.
func (c *Checker) Run(ctx context.Context, targets func() []netip.Addr) {
	t := time.NewTicker(CheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if list := targets(); len(list) > 0 {
			c.Round(ctx, list)
		}
	}
}
