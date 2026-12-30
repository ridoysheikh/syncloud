package netcfg

// While the controller is away nobody takes a dead server's copies out of a
// service's address, so the node tries each copy itself and leaves out those
// that accept no connection. Database addresses have their own check
// (leader.go), and UDP cannot be tried this way.

import (
	"context"
	"maps"
	"net"
	"slices"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

const (
	copyTimeout = 1500 * time.Millisecond
	// copyDeadAfter failed tries in a row take a copy out of its address.
	copyDeadAfter = 2
)

// dead are the copies the node could not reach lately.
func (m *Manager) dead() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deadLocked()
}

func (m *Manager) deadLocked() map[string]bool {
	out := map[string]bool{}
	for addr, n := range m.copyFails {
		if n >= copyDeadAfter {
			out[addr] = true
		}
	}
	return out
}

// withoutCopies takes the dead copies out of each address, unless none would
// be left.
func withoutCopies(svcs []*agentv1.VirtualService, dead map[string]bool) []*agentv1.VirtualService {
	if len(dead) == 0 {
		return svcs
	}
	out := slices.Clone(svcs)
	for i, vs := range out {
		for j, p := range vs.GetPorts() {
			if !canTry(p) {
				continue
			}
			live := slices.DeleteFunc(slices.Clone(p.GetBackends()), func(b string) bool { return dead[b] })
			if len(live) == 0 || len(live) == len(p.GetBackends()) {
				continue
			}
			c := proto.Clone(out[i]).(*agentv1.VirtualService)
			c.Ports[j].Backends = live
			out[i] = c
		}
	}
	return out
}

func canTry(p *agentv1.VirtualPort) bool {
	return p.GetProtocol() == "tcp" && p.GetLeader() == nil
}

// tryCopies connects to every copy at once, and applies again when the answer
// changes what an address holds.
func (m *Manager) tryCopies(ctx context.Context) {
	m.mu.Lock()
	all := everyCopy(m.discovery.GetServices())
	m.mu.Unlock()
	addrs := map[string]bool{}
	for _, vs := range all {
		for _, p := range vs.GetPorts() {
			if canTry(p) && len(p.GetBackends()) > 1 {
				for _, b := range p.GetBackends() {
					addrs[b] = true
				}
			}
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	failed := map[string]bool{}
	for addr := range addrs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := (&net.Dialer{Timeout: copyTimeout}).DialContext(ctx, "tcp", addr)
			if err != nil {
				mu.Lock()
				failed[addr] = true
				mu.Unlock()
				return
			}
			c.Close()
		}()
	}
	wg.Wait()
	m.mu.Lock()
	before := m.deadLocked()
	fails := map[string]int{}
	for addr := range failed {
		fails[addr] = m.copyFails[addr] + 1
	}
	if !m.connected {
		m.copyFails = fails
	}
	changed := !maps.Equal(before, m.deadLocked())
	now := m.deadLocked()
	m.mu.Unlock()
	if changed {
		m.log.Warn("controller away: leaving out copies that do not answer", "copies", slices.Sorted(maps.Keys(now)))
		m.Kick()
	}
}
