// What this controller's data directory holds, kept across restarts: an
// election must not pick data that fell behind (Phase 30d).

package main

import (
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/ha"
)

type copyRecord struct {
	dir string

	mu      sync.Mutex
	cur     *ha.Copy
	written ha.Copy // as on disk
}

func openCopyRecord(dir string) *copyRecord {
	r := &copyRecord{dir: dir}
	// Unreadable is the same as none: it is rebuilt by the next copy.
	if c, err := ha.ReadCopy(dir); err == nil && c != nil {
		r.cur, r.written = c, *c
	}
	return r
}

func (r *copyRecord) get() *ha.Copy {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur == nil {
		return nil
	}
	c := *r.cur
	return &c
}

// note keeps c. It reaches the disk at once when whose data it is changes,
// and otherwise at most once a second.
func (r *copyRecord) note(c ha.Copy) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cur = &c
	w := r.written
	if w.Epoch == c.Epoch && w.Led == c.Led && w.Partial == c.Partial && c.Synced.Sub(w.Synced) >= 0 && c.Synced.Sub(w.Synced) < time.Second {
		return
	}
	// Failing to write costs a person's order after a restart, no more.
	if err := ha.WriteCopy(r.dir, c); err == nil {
		r.written = c
	}
}
