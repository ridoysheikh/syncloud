package dbs

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// PGStats is what a PostgreSQL leader reports about its use. The platform's
// own connections and statements are not counted.
type PGStats struct {
	At                                  time.Time
	Connections, Active, MaxConnections int64
	// Counters since the server started: statements run by clients, and
	// transactions and block reads of the client databases.
	Queries, Tx, BlocksHit, BlocksRead int64
	SizeBytes, UptimeSeconds           int64
	// Between the two latest probes. HitRate is -1 without block reads.
	QPS, TPS, HitRate float64
}

// rates fills the per-second figures from the previous probe's counters.
func (s *PGStats) rates(prev *PGStats) {
	s.QPS, s.TPS, s.HitRate = 0, 0, -1
	if prev == nil {
		return
	}
	dt := s.At.Sub(prev.At).Seconds()
	if dt <= 0 {
		return
	}
	// Counters start over after a restart, a failover or a stats reset.
	per := func(a, b int64) float64 { return float64(max(0, b-a)) / dt }
	s.QPS, s.TPS = per(prev.Queries, s.Queries), per(prev.Tx, s.Tx)
	hit, read := max(0, s.BlocksHit-prev.BlocksHit), max(0, s.BlocksRead-prev.BlocksRead)
	if hit+read > 0 {
		s.HitRate = float64(hit) / float64(hit+read) * 100
	}
}

// statsConn is the connection one cluster's statistics are read over, kept
// between probes.
type statsConn struct {
	ip     string
	c      *pgx.Conn
	size   int64
	sizeAt time.Time
}

// Database sizes are read from every file of the cluster: not at every probe.
const sizeEvery = time.Minute

const pgStatsQuery = `
WITH act AS (
  SELECT state FROM pg_stat_activity WHERE backend_type = 'client backend' AND usename IS DISTINCT FROM $1
), db AS (
  SELECT coalesce(sum(xact_commit + xact_rollback), 0)::bigint AS tx,
         coalesce(sum(blks_hit), 0)::bigint AS hit, coalesce(sum(blks_read), 0)::bigint AS miss
  FROM pg_stat_database WHERE datname NOT IN ('postgres', 'template0', 'template1')
)
SELECT (SELECT count(*) FROM act), (SELECT count(*) FROM act WHERE state = 'active'),
       current_setting('max_connections')::bigint,
       (SELECT coalesce(sum(s.calls), 0)::bigint FROM pg_stat_statements s JOIN pg_roles r ON r.oid = s.userid WHERE r.rolname <> $1),
       db.tx, db.hit, db.miss, extract(epoch FROM now() - pg_postmaster_start_time())::bigint
FROM db`

// pgStats reads the leader's statistics. prev is the last reading, for rates.
func (m *Manager) pgStats(ctx context.Context, d store.Database, ip string, sec Secrets, prev *PGStats) (*PGStats, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	sc := m.stats[d.ID]
	if sc != nil && (sc.ip != ip || sc.c.IsClosed()) {
		m.closeStats(d.ID)
		sc = nil
	}
	if sc == nil {
		c, err := pgConnect(ctx, ip, sec, "postgres")
		if err != nil {
			return nil, err
		}
		// Statements are counted by this extension (its library is always
		// loaded). It fails on a read-only cluster that never had it.
		if _, err := c.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pg_stat_statements`); err != nil {
			_ = c.Close(ctx)
			return nil, err
		}
		sc = &statsConn{ip: ip, c: c}
		m.stats[d.ID] = sc
	}
	s := &PGStats{At: m.now()}
	err := sc.c.QueryRow(ctx, pgStatsQuery, pgSuperuser).Scan(&s.Connections, &s.Active, &s.MaxConnections,
		&s.Queries, &s.Tx, &s.BlocksHit, &s.BlocksRead, &s.UptimeSeconds)
	if err == nil && s.At.Sub(sc.sizeAt) >= sizeEvery {
		err = sc.c.QueryRow(ctx, `SELECT coalesce(sum(pg_database_size(oid)), 0)::bigint FROM pg_database WHERE NOT datistemplate`).Scan(&sc.size)
		sc.sizeAt = s.At
	}
	if err != nil {
		m.closeStats(d.ID)
		return nil, err
	}
	s.SizeBytes = sc.size
	s.rates(prev)
	return s, nil
}

func (m *Manager) closeStats(id string) {
	if sc := m.stats[id]; sc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = sc.c.Close(ctx)
		delete(m.stats, id)
	}
}

// writePGSamples records a cluster's figures as the same series Valkey uses,
// where they mean the same.
func writePGSamples(b *strings.Builder, d store.Database, leader store.DatabaseMember, s *PGStats) {
	lb := labelsFor(d, leader.ID, []store.DatabaseMember{leader})
	samples := []struct {
		name string
		v    float64
	}{
		{"syncloud_db_up", 1},
		{"syncloud_db_is_primary", 1},
		{"syncloud_db_connected_clients", float64(s.Connections)},
		{"syncloud_db_ops_per_sec", s.QPS},
		{"syncloud_db_tx_per_sec", s.TPS},
		{"syncloud_db_size_bytes", float64(s.SizeBytes)},
	}
	if s.HitRate >= 0 {
		samples = append(samples, struct {
			name string
			v    float64
		}{"syncloud_db_cache_hit_percent", s.HitRate})
	}
	for _, x := range samples {
		fmt.Fprintf(b, "%s{%s} %s\n", x.name, lb, strconv.FormatFloat(x.v, 'f', -1, 64))
	}
}
