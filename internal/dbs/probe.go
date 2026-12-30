package dbs

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// heard is what one database's running members answered, by member ID. A
// member in neither map of its pair was not asked.
type heard struct {
	patroni                    map[string]patroniStatus
	sentinels                  map[string]sentinelView
	infos                      map[string]string
	silent, noSentinel, noInfo map[string]error
}

func askPatroni(ctx context.Context, members []store.DatabaseMember) heard {
	var h heard
	h.patroni, h.silent = askAll(ctx, members, KindData, func(ctx context.Context, mb store.DatabaseMember) (patroniStatus, error) {
		return patroniGet(ctx, mb.IP)
	})
	return h
}

// ask puts a database's questions to all its members at once.
func (m *Manager) ask(ctx context.Context, d store.Database) (h heard) {
	sec, err := m.secrets(d)
	if err != nil || d.Deleting {
		return h
	}
	members, err := m.st.DatabaseMembers(ctx, d.ID)
	if err != nil {
		return h
	}
	if d.Engine == EnginePostgres {
		return askPatroni(ctx, members)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		h.sentinels, h.noSentinel = askAll(ctx, members, KindSentinel, func(ctx context.Context, mb store.DatabaseMember) (sentinelView, error) {
			return sentinelState(ctx, m.cl.get(addr(mb.IP, SentinelPort), "", sec.AdminPassword), d.Name)
		})
	}()
	go func() {
		defer wg.Done()
		h.infos, h.noInfo = askAll(ctx, members, KindData, func(ctx context.Context, mb store.DatabaseMember) (string, error) {
			return m.cl.get(addr(mb.IP, Port), adminUser, sec.AdminPassword).Info(ctx, "all").Result()
		})
	}()
	wg.Wait()
	return h
}

// askEvery asks the members of every database at the same time: a dead server
// holds members of many, and one after another their silence adds up.
func (m *Manager) askEvery(ctx context.Context, dbs []store.Database) map[string]heard {
	out := make([]heard, len(dbs))
	var wg sync.WaitGroup
	for i, d := range dbs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = m.ask(ctx, d)
		}()
	}
	wg.Wait()
	byID := make(map[string]heard, len(dbs))
	for i, d := range dbs {
		byID[d.ID] = out[i]
	}
	return byID
}

// probe asks every running member and acts on the answers.
func (m *Manager) probe(ctx context.Context, d store.Database) {
	m.read(ctx, d, m.ask(ctx, d))
}

// read acts on what a database's members answered: sentinels say which member
// is primary, data members report INFO. It applies the current memory and
// policy with CONFIG SET, follows failovers and records metrics.
func (m *Manager) read(ctx context.Context, d store.Database, h heard) {
	if d.Deleting {
		return
	}
	spec, err := parseSpec(d.Spec)
	if err != nil {
		return
	}
	st := parseState(d.State)
	sec, err := m.secrets(d)
	if err != nil {
		return
	}
	members, err := m.st.DatabaseMembers(ctx, d.ID)
	if err != nil {
		return
	}
	if d.Engine == EnginePostgres {
		_ = spec
		m.readPostgres(ctx, d, st, sec, members, h)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	now := m.now()

	var named []string // the primary each sentinel names
	home := m.homeRegion(ctx, d, spec, st, dataMembers(members))
	downAfter := sentinelDownAfter(m.farthest(ctx, members))
	for _, mb := range members {
		if mb.Kind != KindSentinel || mb.IP == "" || mb.State != store.TaskRunning {
			continue
		}
		l := &Live{At: now, Role: "sentinel"}
		sc := m.cl.get(addr(mb.IP, SentinelPort), "", sec.AdminPassword)
		v, ok := h.sentinels[mb.ID]
		err := h.noSentinel[mb.ID]
		if !ok && err == nil {
			continue // started since the questions went out
		}
		// Patience with a slow line, set at run time and kept by the sentinel
		// (valkey_places.go). Small changes are left alone.
		if err == nil && v.DownAfter > 0 && (downAfter > v.DownAfter || v.DownAfter-downAfter >= 2*time.Second) {
			if err := sc.Do(ctx, "SENTINEL", "SET", d.Name, "down-after-milliseconds", downAfter.Milliseconds()).Err(); err != nil {
				m.log.Debug("set the sentinel's patience", "database", d.Name, "member", memberName(mb), "err", err)
			}
		}
		if err != nil {
			l.Error = err.Error()
		} else {
			l.KnownReplicas, l.KnownPeers = v.Replicas, v.Peers
			named = append(named, v.Primary)
		}
		m.setLive(mb.ID, l)
	}

	var lines strings.Builder
	var masters []int
	var primaryOffset int64
	offsets := map[string]int64{}
	for _, mb := range members {
		if mb.Kind != KindData || mb.IP == "" || mb.State != store.TaskRunning {
			continue
		}
		cl := m.cl.get(addr(mb.IP, Port), adminUser, sec.AdminPassword)
		prev := m.liveOf(mb.ID)
		l := &Live{At: now}
		raw, ok := h.infos[mb.ID]
		if !ok && h.noInfo[mb.ID] == nil {
			continue
		}
		if err := h.noInfo[mb.ID]; err != nil {
			l.Error = err.Error()
			m.setLive(mb.ID, l)
			continue
		}
		if d.Engine == EngineValkey && len(members) > 1 {
			// The user nodes ask "who is primary" with while the controller is
			// away (Phase 30a). Set at run time, so nothing restarts.
			if err := cl.Do(ctx, "ACL", "SETUSER", leaderUser, "reset", "on", ">"+leaderPassword(sec), "+role", "+ping").Err(); err != nil {
				m.log.Debug("add the role user", "database", d.Name, "member", memberName(mb), "err", err)
			}
		}
		info := parseInfo(raw)
		l.Info, l.Role = info, info["role"]
		l.LinkUp = info["master_link_status"] == "up"
		if l.Role == "master" {
			masters = append(masters, mb.Ordinal)
			primaryOffset = info.Int("master_repl_offset")
		} else {
			offsets[mb.ID] = info.Int("slave_repl_offset")
		}
		// CPU over the last probe, as % of one core.
		cpu := info.Float("used_cpu_sys") + info.Float("used_cpu_user")
		if prev != nil && prev.Info != nil {
			if dt := now.Sub(prev.At).Seconds(); dt > 0 {
				pc := prev.Info.Float("used_cpu_sys") + prev.Info.Float("used_cpu_user")
				l.Info["_cpu_percent"] = strconv.FormatFloat(max(0, (cpu-pc)/dt*100), 'f', 2, 64)
			}
		}
		// The current size and policy, applied online.
		if want := int64(st.MemoryMiB) << 20; want > 0 && info.Int("maxmemory") != want {
			if err := cl.Do(ctx, "CONFIG", "SET", "maxmemory", strconv.FormatInt(want, 10)).Err(); err != nil {
				m.log.Warn("set maxmemory", "database", d.Name, "member", memberName(mb), "err", err)
			}
		}
		if info["maxmemory_policy"] != "" && info["maxmemory_policy"] != spec.EvictionPolicy {
			_ = cl.Do(ctx, "CONFIG", "SET", "maxmemory-policy", spec.EvictionPolicy).Err()
		}
		if d.Engine == EngineValkey && l.Role == "slave" && info["slave_priority"] != "" {
			want := strconv.Itoa(valkeyPriority(m.regionOf(mb.NodeID), home, across(spec)))
			if info["slave_priority"] != want {
				if err := cl.Do(ctx, "CONFIG", "SET", "replica-priority", want).Err(); err != nil {
					m.log.Warn("set replica priority", "database", d.Name, "member", memberName(mb), "err", err)
				}
			}
		}
		m.setLive(mb.ID, l)
		writeSamples(&lines, d, mb, l)
	}
	for id, off := range offsets {
		if l := m.liveOf(id); l != nil && primaryOffset > 0 {
			l.LagBytes = max(0, primaryOffset-off)
			fmt.Fprintf(&lines, "syncloud_db_replication_lag_bytes{%s} %d\n", labelsFor(d, id, members), l.LagBytes)
		}
	}

	// Which member is primary: Sentinel's choice, else the one master.
	primary := st.Primary
	if len(named) > 0 {
		if ord, ok := votedPrimary(named, d, st.Primary); ok {
			primary = ord
		}
	} else if !spec.HasSentinels() && len(masters) == 1 {
		primary = masters[0]
	}
	if primary != st.Primary && memberExists(members, primary) {
		m.log.Info("database primary changed", "database", d.Name, "from", "m"+strconv.Itoa(st.Primary), "to", "m"+strconv.Itoa(primary))
		m.event(ctx, d.ID, "failover", "m"+strconv.Itoa(st.Primary), "m"+strconv.Itoa(primary), "Sentinel promoted a replica", "sentinel")
		st.Primary = primary
		if err := m.st.SetDatabaseState(ctx, d.ID, encode(st)); err == nil {
			m.publish(ctx, d.ID)
			m.changed() // the read-write VIP follows the new primary
		}
	}
	if m.Metrics != nil && lines.Len() > 0 {
		if err := m.Metrics.Import(ctx, lines.String()); err != nil {
			m.log.Debug("database metrics", "err", err)
		}
	}
}

func (m *Manager) setLive(id string, l *Live) {
	m.mu.Lock()
	m.live[id] = l
	m.mu.Unlock()
}

// votedPrimary is the member most sentinels name. One that was cut off still
// names the old primary for a while, so no single answer counts. A tie keeps
// the present primary when it is among them.
func votedPrimary(named []string, d store.Database, present int) (int, bool) {
	votes := map[int]int{}
	var best int
	found := false
	for _, host := range named {
		ord, ok := ordinalOf(host, d)
		if !ok {
			continue
		}
		votes[ord]++
		if !found || votes[ord] > votes[best] {
			best, found = ord, true
		}
	}
	if found && votes[present] == votes[best] {
		best = present
	}
	return best, found
}

// ordinalOf maps "m<n>.<db>…" to n.
func ordinalOf(host string, d store.Database) (int, bool) {
	rest, ok := strings.CutPrefix(host, "m")
	if !ok {
		return 0, false
	}
	n, suffix, ok := strings.Cut(rest, ".")
	if !ok || suffix != Host(d) {
		return 0, false
	}
	i, err := strconv.Atoi(n)
	return i, err == nil
}

func memberExists(ms []store.DatabaseMember, ord int) bool {
	for _, x := range ms {
		if x.Kind == KindData && x.Ordinal == ord {
			return true
		}
	}
	return false
}

func labelsFor(d store.Database, memberID string, ms []store.DatabaseMember) string {
	name := ""
	for _, x := range ms {
		if x.ID == memberID {
			name = memberName(x)
		}
	}
	return fmt.Sprintf(`database_id=%q,project=%q,environment=%q,database=%q,member=%q`, d.ID, d.Project, d.Environment, d.Name, name)
}

// writeSamples turns a member's INFO into metrics (§9.1).
func writeSamples(b *strings.Builder, d store.Database, mb store.DatabaseMember, l *Live) {
	lb := fmt.Sprintf(`database_id=%q,project=%q,environment=%q,database=%q,member=%q`, d.ID, d.Project, d.Environment, d.Name, memberName(mb))
	i := l.Info
	primary := 0
	if l.Role == "master" {
		primary = 1
	}
	for _, s := range []struct {
		name string
		v    float64
	}{
		{"syncloud_db_up", 1},
		{"syncloud_db_is_primary", float64(primary)},
		{"syncloud_db_used_memory_bytes", i.Float("used_memory")},
		{"syncloud_db_maxmemory_bytes", i.Float("maxmemory")},
		{"syncloud_db_ops_per_sec", i.Float("instantaneous_ops_per_sec")},
		{"syncloud_db_connected_clients", i.Float("connected_clients")},
		{"syncloud_db_keys", float64(i.Keys())},
		{"syncloud_db_cpu_percent", i.Float("_cpu_percent")},
		{"syncloud_db_commands_total", i.Float("total_commands_processed")},
		{"syncloud_db_keyspace_hits_total", i.Float("keyspace_hits")},
		{"syncloud_db_keyspace_misses_total", i.Float("keyspace_misses")},
		{"syncloud_db_evicted_keys_total", i.Float("evicted_keys")},
		{"syncloud_db_expired_keys_total", i.Float("expired_keys")},
		{"syncloud_db_net_input_bytes_total", i.Float("total_net_input_bytes")},
		{"syncloud_db_net_output_bytes_total", i.Float("total_net_output_bytes")},
	} {
		fmt.Fprintf(b, "%s{%s} %s\n", s.name, lb, strconv.FormatFloat(s.v, 'f', -1, 64))
	}
}
