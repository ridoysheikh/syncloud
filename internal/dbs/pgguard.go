package dbs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Protections for a PostgreSQL cluster whose data can be lost (Phase 29a).
// A restored controller sends members to servers that no longer hold their
// volumes: such a member must neither start empty nor write over the archive
// that can bring the data back.

// refuseBootstrap replaces Patroni's bootstrap on a cluster that already had
// data: it fails, so Patroni never runs initdb or an old restore again.
// Replicas are not affected; they clone from the primary or the archive.
const refuseBootstrap = `sh -c 'echo "SynCloud: this database has lost its data and will not be initialised empty. Restore it from a backup." >&2; exit 1'`

// HasData reports whether the cluster ever had a primary, so that an empty
// data directory means lost data.
func (s State) HasData() bool { return s.Bootstrapped || s.Initialized }

// observeLeader records that the cluster has data once a primary runs, and,
// once the database is established, which database system it is (a first
// bootstrap that fails late may initialise again). It reports whether the
// state changed.
func observeLeader(st *State, leader int, systemID string) bool {
	if leader < 0 {
		return false
	}
	changed := false
	if !st.Initialized {
		st.Initialized, changed = true, true
	}
	if st.Bootstrapped && st.SystemID == "" && systemID != "" {
		st.SystemID, changed = systemID, true
	}
	return changed
}

// foreignCluster reports a primary that is not this database's cluster: it
// was initialised anew, so its data is not the database's.
func foreignCluster(st State, systemID string) bool {
	return st.SystemID != "" && systemID != "" && systemID != st.SystemID
}

// protectPgSpec adds the protections to a Patroni member's spec; other specs
// are left alone. It runs after the spec hash is taken, so running members
// are not restarted for it: a member gets it whenever it is (re)sent, which
// is always the case after its data is gone.
func protectPgSpec(ts *agentv1.TaskSpec, hasData bool) error {
	enc := ts.Env["PATRONI_CONFIG_B64"]
	if enc == "" {
		return nil
	}
	if ts.Env["WALG_S3_PREFIX"] != "" {
		ts.Env["WALG_PREVENT_WAL_OVERWRITE"] = "true"
	}
	if !hasData {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return fmt.Errorf("patroni config: %w", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("patroni config: %w", err)
	}
	bs, ok := cfg["bootstrap"].(map[string]any)
	if !ok {
		return fmt.Errorf("patroni config has no bootstrap section")
	}
	delete(bs, "walg")
	bs["method"] = "refuse"
	bs["refuse"] = map[string]any{"command": refuseBootstrap}
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("patroni config: %w", err)
	}
	ts.Env["PATRONI_CONFIG_B64"] = base64.StdEncoding.EncodeToString(out)
	return nil
}

// patroniBootstrapFailed is what Patroni prints as it exits after a failed
// bootstrap, which on a cluster with data is the refusal above.
const patroniBootstrapFailed = "Failed to bootstrap cluster"

// healthDataMissing is the health of a cluster that lost its data.
const healthDataMissing = "data-missing"

// dataMissingAfter is how long the bootstrap must keep failing, with no
// primary seen, before the data counts as lost: when only etcd and one member
// are empty, that member can fail just before a survivor takes over.
const dataMissingAfter = 30 * time.Second

// onTaskEvent marks a cluster data-missing when a member of it, which had
// data, keeps failing to bootstrap while no other member leads. The mark is
// kept in memory: after a controller restart the member reports again within
// minutes.
func (m *Manager) onTaskEvent(_ store.Node, e *agentv1.TaskEvent) {
	if !strings.HasPrefix(e.GetTaskId(), MemberPrefix) || e.GetKind() != "exited" || !strings.Contains(e.GetMessage(), patroniBootstrapFailed) {
		return
	}
	ctx := context.Background()
	mb, err := m.st.DatabaseMemberByID(ctx, e.GetTaskId())
	if err != nil || mb.Kind != KindData {
		return
	}
	d, err := m.st.DatabaseByID(ctx, mb.DatabaseID)
	if err != nil || d.Engine != EnginePostgres || d.Deleting || !parseState(d.State).HasData() {
		return
	}
	members, err := m.st.DatabaseMembers(ctx, d.ID)
	if err != nil || m.pgHasLeader(members) {
		return
	}
	now := m.now()
	m.mu.Lock()
	since, seen := m.suspect[d.ID]
	if !seen {
		m.suspect[d.ID] = now
	}
	m.mu.Unlock()
	if seen && now.Sub(since) >= dataMissingAfter {
		m.markDataMissing(ctx, d, mb, "the data is gone; it will not be initialised empty: restore it from a backup")
	}
}

// markDataMissing marks a cluster, recording the loss once.
func (m *Manager) markDataMissing(ctx context.Context, d store.Database, mb store.DatabaseMember, why string) {
	m.mu.Lock()
	known := m.missing[d.ID]
	m.missing[d.ID] = true
	m.mu.Unlock()
	if known {
		return
	}
	m.log.Error("database lost its data", "database", d.Name, "member", memberName(mb), "reason", why)
	m.event(ctx, d.ID, healthDataMissing, memberName(mb), "", why, "operator")
	m.publish(ctx, d.ID)
	m.changed()
}

// pgHasLeader reports whether a running data member answers as the primary.
func (m *Manager) pgHasLeader(members []store.DatabaseMember) bool {
	for _, mb := range members {
		if mb.Kind != KindData || mb.State != store.TaskRunning {
			continue
		}
		if l := m.liveOf(mb.ID); l != nil && l.Role == "master" && l.Error == "" {
			return true
		}
	}
	return false
}

func (m *Manager) dataMissing(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.missing[id]
}

// clearDataMissing forgets the mark and the failures that led to it: a
// primary runs again, or the database is gone.
func (m *Manager) clearDataMissing(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.missing, id)
	delete(m.suspect, id)
}
