// The second copy of metrics and logs (Phase 30g): the leader writes to its
// own stores and to one standby's, over the controllers' own connection.

package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/fanout"
	"github.com/ridoysheikh/syncloud/internal/ha"
	"github.com/ridoysheikh/syncloud/internal/replica"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// copyQueue is what one kind of data waits in: 64 MB for both.
const copyQueue = 32 << 20

// pickStandby chooses who holds the copy: the one that has it now while it is
// usable, else the most up to date, which leads next.
func pickStandby(current string, progress map[string]replica.Progress) string {
	if progress[current].Copy {
		return current
	}
	best := ""
	for _, name := range slices.Sorted(maps.Keys(progress)) {
		p := progress[name]
		if p.Copy && (best == "" || p.Behind < progress[best].Behind) {
			best = name
		}
	}
	return best
}

// copies are the writers of the second copy.
type copies struct {
	writers []*fanout.Writer

	mu   sync.Mutex
	node string
}

// add sends what w is given to a standby too. Call it before w is used.
func (c *copies) add(ctx context.Context, h *standbys, st *store.Store, what, path string, w *fanout.Writer, log *slog.Logger) {
	if h == nil {
		return
	}
	c.writers = append(c.writers, w)
	key := "copy." + what
	if v, ok, err := st.GetSetting(ctx, key); err == nil && ok {
		_ = json.Unmarshal([]byte(v), &w.Was)
	}
	w.Limit = copyQueue
	w.Changed = func(s fanout.State) {
		b, _ := json.Marshal(s)
		if err := st.SetSetting(context.WithoutCancel(ctx), key, string(b)); err != nil {
			log.Warn("record since when the standby has a copy", "what", what, "err", err)
		}
	}
	w.Second = func() (*http.Client, string, string, bool) { return c.target(h, path) }
	go w.Run(ctx)
}

// target is where the copy goes now.
func (c *copies) target(h *standbys, path string) (*http.Client, string, string, bool) {
	svc := h.copier.Load()
	if svc == nil || h.transport == nil {
		return nil, "", "", false
	}
	c.mu.Lock()
	c.node = pickStandby(c.node, svc.Progress())
	node := c.node
	c.mu.Unlock()
	for _, v := range h.cluster.Voters {
		if v.Name == node && v.Role == ha.Standby && v.ID != h.local.Self {
			return h.transport.Client(ha.Peer{ID: v.ID, Addr: v.Addr, Role: v.Role}), "http://" + v.ID + path, node, true
		}
	}
	return nil, "", "", false
}

// history is the standby that holds the copy and since when it has both
// metrics and logs ("" while neither was sent).
func (c *copies) history() (string, time.Time) {
	var node string
	var since time.Time
	for _, w := range c.writers {
		s := w.State()
		if s.Node == "" || node != "" && s.Node != node {
			continue
		}
		node = s.Node
		if s.Since.After(since) {
			since = s.Since
		}
	}
	return node, since
}
