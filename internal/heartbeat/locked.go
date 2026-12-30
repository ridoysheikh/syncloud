package heartbeat

import "sync"

// lockedString is a string shared by the sender and the API.
type lockedString struct {
	mu sync.Mutex
	v  string
}

func (l *lockedString) set(v string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.v = v
}

func (l *lockedString) get() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.v
}
