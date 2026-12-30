package backup

import (
	"context"
	"strings"
	"time"
)

// Changes (Phase 30f): without a standby the storage is the only other copy,
// so what the audit log says changed is backed up within five minutes, on top
// of the backups taken on schedule. An idle cluster adds none.

const (
	// changeEvery is the least time between backups, so that one of a change
	// finishes within five minutes of it.
	changeEvery  = 4 * time.Minute
	keepChanges  = 12
	changeSuffix = "-change"
)

type dueKind int

const (
	dueNot dueKind = iota
	dueScheduled
	dueChange
)

func backupName(at time.Time, change bool) string {
	name := "syncloud-" + at.UTC().Format("20060102T150405Z")
	if change {
		name += changeSuffix
	}
	return name + Ext
}

func isChangeBackup(name string) bool { return strings.HasSuffix(name, changeSuffix+Ext) }

// due says which backup should be taken now; kicked: one was asked for.
func (m *Manager) due(ctx context.Context, kicked bool) dueKind {
	m.mu.Lock()
	cfg, st := m.cfg, m.status
	m.mu.Unlock()
	if cfg == nil {
		return dueNot
	}
	now := m.now()
	scheduled := st.LastScheduledAt
	if scheduled == nil {
		scheduled = st.LastRunAt
	}
	if scheduled == nil || now.Sub(*scheduled) >= time.Duration(cfg.IntervalMinutes)*time.Minute {
		return dueScheduled
	}
	if kicked && kickDelay(now, st.LastRunAt) == 0 {
		return dueScheduled
	}
	if (m.Alone != nil && !m.Alone()) || (st.LastRunAt != nil && now.Sub(*st.LastRunAt) < changeEvery) {
		return dueNot
	}
	if changed, err := m.st.LastChange(ctx); err == nil && changed > st.BackedUpChange {
		return dueChange
	}
	return dueNot
}
