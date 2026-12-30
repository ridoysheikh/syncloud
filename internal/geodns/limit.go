package geodns

import (
	"net/netip"
	"sync"
	"time"
)

const (
	// perSecond answers go to one /24 or /56 over UDP, whose sender can be
	// forged: beyond it the reply is empty and says "ask over TCP".
	perSecond = 20
	// maxNetworks bounds the memory a flood of forged senders can take.
	maxNetworks = 50_000
)

type limiter struct {
	mu   sync.Mutex
	seen map[netip.Prefix]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

func (l *limiter) allow(from netip.Addr, now time.Time) bool {
	bits := 24
	if from.Is6() {
		bits = 56
	}
	net, err := from.Prefix(bits)
	if err != nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.seen[net]
	if b == nil {
		if l.seen == nil || len(l.seen) >= maxNetworks {
			l.seen = map[netip.Prefix]*bucket{}
		}
		b = &bucket{tokens: perSecond, at: now}
		l.seen[net] = b
	}
	b.tokens = min(perSecond, b.tokens+now.Sub(b.at).Seconds()*perSecond)
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
