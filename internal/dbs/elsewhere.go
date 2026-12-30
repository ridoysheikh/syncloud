package dbs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Databases with no copy left (Phase 30f): by default they wait for their
// server. Asked to, one is restored on another from its backups after a
// while. The restore writes a new archive folder, and the old server's data
// is left alone; its member is stopped when it returns.

const (
	// elsewhereLeast is the shortest wait that may be chosen.
	elsewhereLeast = 10
	// elsewhereRetry is the wait after a restore that could not start.
	elsewhereRetry = 5 * time.Minute
)

// elsewhere restores d on another server once every data member's server has
// been gone for as long as its settings allow.
func (m *Manager) elsewhere(ctx context.Context, d store.Database) {
	now := m.now()
	m.mu.Lock()
	if m.up.IsZero() {
		m.up = now // how long this controller has been watching
	}
	up, tried := m.up, m.tried[d.ID]
	m.mu.Unlock()
	spec, err := parseSpec(d.Spec)
	if err != nil || d.Deleting || spec.RestoreAfterMinutes == nil || *spec.RestoreAfterMinutes == 0 ||
		now.Sub(tried) < elsewhereRetry || backup.StandbyError(m.Standby) != nil || m.backupHeld(d.ID) {
		return
	}
	members, err := m.st.DatabaseMembers(ctx, d.ID)
	if err != nil {
		return
	}
	data := dataMembers(members)
	if len(data) == 0 {
		return
	}
	var since time.Time // when the last of them was lost
	var used []string
	for _, mb := range data {
		n, ok := m.nodes.Get(mb.NodeID)
		if ok && (n.Connected || n.Status != store.NodeNotReady || m.nodes.Held(mb.NodeID)) {
			return
		}
		used = append(used, n.Name)
		at := up
		if ok && n.StatusAt.After(at) {
			at = n.StatusAt
		}
		if at.After(since) {
			since = at
		}
	}
	wait := time.Duration(*spec.RestoreAfterMinutes) * time.Minute
	if now.Sub(since) < wait {
		return
	}
	// Without somewhere to go, the server's return is the only way back.
	if !slices.ContainsFunc(m.nodes.List(), func(n nodes.View) bool {
		return n.Connected && n.Status == store.NodeReady && !slices.Contains(used, n.Name) &&
			(len(spec.Nodes) == 0 || slices.Contains(spec.Nodes, n.Name))
	}) {
		return
	}
	m.mu.Lock()
	if m.tried == nil {
		m.tried = map[string]time.Time{}
	}
	m.tried[d.ID] = now
	m.mu.Unlock()
	if d.Engine == EnginePostgres {
		err = m.StartRebuild(ctx, d.ID, since, nil)
	} else {
		err = m.RebuildValkey(ctx, d.ID, since)
	}
	if err != nil {
		m.log.Warn("restore a database elsewhere", "database", d.Name, "err", err)
		why := "cannot be restored on another server: " + err.Error()
		if why != d.Status {
			_ = m.st.SetDatabaseStatus(ctx, d.ID, why)
			m.publish(ctx, d.ID)
		}
		return
	}
	m.event(ctx, d.ID, "restore", "", d.Name, fmt.Sprintf("its server has been gone %d minutes: restored on another, as set", *spec.RestoreAfterMinutes), "syncloud")
}
