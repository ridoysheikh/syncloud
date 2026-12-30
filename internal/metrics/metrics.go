// Package metrics stores task resource samples from the agents in
// VictoriaMetrics and reads them back for the dashboard (§9.1).
package metrics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/fanout"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// ErrDisabled means no VictoriaMetrics is configured.
var ErrDisabled = errors.New("metrics storage is not configured")

type sample struct {
	node string
	m    *agentv1.TaskMetrics
	raw  string // or Prometheus text lines
}

type Store struct {
	url  string
	http *http.Client
	log  *slog.Logger
	in   chan sample
	copy *fanout.Writer

	mu     sync.Mutex
	latest map[string]latestSample // task ID -> newest container sample
}

type latestSample struct {
	m     *agentv1.TaskMetrics
	at    time.Time
	rates Rates
}

// Rates is what a container transfers per second, in bytes, between its two
// newest samples.
type Rates struct {
	NetIn, NetOut, DiskRead, DiskWrite float64
}

// Rates is a task's current network and disk throughput; zero until it has
// two samples.
func (s *Store) Rates(taskID string) Rates {
	if s == nil {
		return Rates{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.latest[taskID]
	if !ok || time.Since(l.at) > latestFor {
		return Rates{}
	}
	return l.rates
}

func ratesBetween(prev, cur *agentv1.TaskMetrics) Rates {
	dt := float64(cur.GetAtUnixMs()-prev.GetAtUnixMs()) / 1000
	if dt <= 0 {
		return Rates{}
	}
	per := func(a, b uint64) float64 {
		if b < a { // the container restarted
			return 0
		}
		return float64(b-a) / dt
	}
	return Rates{
		NetIn: per(prev.GetNetRxBytes(), cur.GetNetRxBytes()), NetOut: per(prev.GetNetTxBytes(), cur.GetNetTxBytes()),
		DiskRead: per(prev.GetBlockReadBytes(), cur.GetBlockReadBytes()), DiskWrite: per(prev.GetBlockWriteBytes(), cur.GetBlockWriteBytes()),
	}
}

// latestFor is how long a task's last sample counts as current.
const latestFor = 45 * time.Second

// Latest is a task's current container usage, as its node last reported it.
func (s *Store) Latest(taskID string) (*agentv1.TaskMetrics, bool) {
	if s == nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.latest[taskID]
	if !ok || time.Since(l.at) > latestFor {
		return nil, false
	}
	return l.m, true
}

// LatestAll is the current usage of every container that reported lately.
func (s *Store) LatestAll() []*agentv1.TaskMetrics {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*agentv1.TaskMetrics, 0, len(s.latest))
	for _, l := range s.latest {
		if time.Since(l.at) <= latestFor {
			out = append(out, l.m)
		}
	}
	return out
}

func (s *Store) keep(ms []*agentv1.TaskMetrics) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.latest == nil {
		s.latest = map[string]latestSample{}
	}
	for _, m := range ms {
		next := latestSample{m: m, at: now}
		if l, ok := s.latest[m.GetTaskId()]; ok && now.Sub(l.at) <= latestFor {
			next.rates = ratesBetween(l.m, m)
		}
		s.latest[m.GetTaskId()] = next
	}
	for id, l := range s.latest {
		if now.Sub(l.at) > latestFor {
			delete(s.latest, id)
		}
	}
}

// New returns a store writing to VictoriaMetrics at baseURL ("" disables it).
func New(baseURL string, log *slog.Logger) *Store {
	url, client := strings.TrimSuffix(baseURL, "/"), &http.Client{Timeout: 15 * time.Second}
	return &Store{url: url, http: client, log: log, in: make(chan sample, 20000), copy: &fanout.Writer{Local: url, Client: client}}
}

// Copy is how writes reach the store; give it a second one to keep a copy
// there (Phase 30g).
func (s *Store) Copy() *fanout.Writer { return s.copy }

// post writes to path of the local store, and of its copy.
func (s *Store) post(ctx context.Context, path string, body []byte) error {
	return s.copy.Post(ctx, path, body)
}

// Add queues samples from a node's heartbeat; it never blocks.
func (s *Store) Add(node string, ms []*agentv1.TaskMetrics) {
	s.keep(ms)
	if s.url == "" {
		return
	}
	for _, m := range ms {
		select {
		case s.in <- sample{node: node, m: m}:
		default: // storage is behind: drop rather than stall heartbeats
		}
	}
}

// AddNode queues a node's own counters from its heartbeat: network traffic
// on all interfaces and over the mesh (§8.4).
func (s *Store) AddNode(node string, hb *agentv1.Heartbeat) {
	if s.url == "" || hb.GetMetrics() == nil {
		return
	}
	ts := time.Now().UnixMilli()
	var b strings.Builder
	m := hb.GetMetrics()
	fmt.Fprintf(&b, "syncloud_node_net_rx_bytes_total{node=%q} %d %d\n", node, m.GetNetRxBytes(), ts)
	fmt.Fprintf(&b, "syncloud_node_net_tx_bytes_total{node=%q} %d %d\n", node, m.GetNetTxBytes(), ts)
	// Gauges for the Overview's history (§10.2).
	fmt.Fprintf(&b, "syncloud_node_cpu_percent{node=%q} %s %d\n", node, strconv.FormatFloat(m.GetCpuPercent(), 'f', 2, 64), ts)
	fmt.Fprintf(&b, "syncloud_node_load1{node=%q} %s %d\n", node, strconv.FormatFloat(m.GetLoad1(), 'f', 2, 64), ts)
	fmt.Fprintf(&b, "syncloud_node_memory_used_bytes{node=%q} %d %d\n", node, m.GetMemoryUsedBytes(), ts)
	fmt.Fprintf(&b, "syncloud_node_memory_total_bytes{node=%q} %d %d\n", node, m.GetMemoryTotalBytes(), ts)
	fmt.Fprintf(&b, "syncloud_node_disk_used_bytes{node=%q} %d %d\n", node, m.GetDiskUsedBytes(), ts)
	fmt.Fprintf(&b, "syncloud_node_disk_total_bytes{node=%q} %d %d\n", node, m.GetDiskTotalBytes(), ts)
	if ns := hb.GetNetwork(); ns != nil {
		var rx, tx uint64
		for _, p := range ns.GetPeers() {
			rx += p.GetRxBytes()
			tx += p.GetTxBytes()
		}
		fmt.Fprintf(&b, "syncloud_node_mesh_rx_bytes_total{node=%q} %d %d\n", node, rx, ts)
		fmt.Fprintf(&b, "syncloud_node_mesh_tx_bytes_total{node=%q} %d %d\n", node, tx, ts)
	}
	select {
	case s.in <- sample{node: node, raw: b.String()}:
	default:
	}
}

// Run writes queued samples in batches until ctx ends.
func (s *Store) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	var buf bytes.Buffer
	n := 0
	flush := func() {
		if n == 0 {
			return
		}
		if err := s.post(ctx, "/api/v1/import/prometheus", buf.Bytes()); err != nil {
			s.log.Warn("write task metrics", "samples", n, "err", err)
		}
		buf.Reset()
		n = 0
	}
	for {
		select {
		case <-ctx.Done():
			return
		case x := <-s.in:
			write(&buf, x)
			if n++; n >= 2000 {
				flush()
			}
		case <-t.C:
			flush()
		}
	}
}

func write(b *bytes.Buffer, x sample) {
	if x.raw != "" {
		b.WriteString(x.raw)
		return
	}
	m := x.m
	labels := fmt.Sprintf(`{task=%q,service_id=%q,project=%q,environment=%q,service=%q,node=%q}`,
		m.GetTaskId(), m.GetServiceId(), m.GetProject(), m.GetEnvironment(), m.GetService(), x.node)
	ts := m.GetAtUnixMs()
	for _, v := range []struct {
		name string
		val  float64
	}{
		{"syncloud_task_cpu_percent", m.GetCpuPercent()},
		{"syncloud_task_memory_bytes", float64(m.GetMemoryBytes())},
		{"syncloud_task_memory_limit_bytes", float64(m.GetMemoryLimitBytes())},
		{"syncloud_task_net_rx_bytes_total", float64(m.GetNetRxBytes())},
		{"syncloud_task_net_tx_bytes_total", float64(m.GetNetTxBytes())},
		{"syncloud_task_block_read_bytes_total", float64(m.GetBlockReadBytes())},
		{"syncloud_task_block_write_bytes_total", float64(m.GetBlockWriteBytes())},
	} {
		fmt.Fprintf(b, "%s%s %s %d\n", v.name, labels, strconv.FormatFloat(v.val, 'f', -1, 64), ts)
	}
}

// unreachable reports a failed request to the metrics database without its
// URL, which carries the whole query.
func unreachable(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return fmt.Errorf("metrics storage unreachable: %w", err)
}

// Series is one line on a chart.
type Series struct {
	Key    string       `json:"key"`    // task ID or service name
	Node   string       `json:"node"`   // per-task series only
	Points [][2]float64 `json:"points"` // [unix ms, value]
}

// Result holds the charts of one query.
type Result struct {
	Start  time.Time           `json:"start"`
	End    time.Time           `json:"end"`
	Step   int                 `json:"stepSeconds"`
	Charts map[string][]Series `json:"charts"` // cpu, memory, netRx, netTx, diskRead, diskWrite
}

// Ranges the dashboard offers, with their query step.
var Ranges = map[string]time.Duration{"15m": 15 * time.Minute, "1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}

// Scope selects the tasks to chart and how to group them.
type Scope struct {
	ServiceID   string // one service, a series per task
	Project     string // or a whole environment, a series per service
	Environment string
}

// Query returns CPU (percent of one core), memory (bytes) and network and
// disk throughput (bytes/s) over the last d.
func (s *Store) Query(ctx context.Context, sc Scope, d time.Duration, now time.Time) (Result, error) {
	if s.url == "" {
		return Result{}, ErrDisabled
	}
	step := max(int(d.Seconds()/120), 10)
	// Points are aligned to the step; end on the next boundary so the newest
	// samples are always included, whatever the range.
	end := time.Unix((now.Unix()/int64(step)+1)*int64(step), 0)
	res := Result{Start: end.Add(-d), End: end, Step: step, Charts: map[string][]Series{}}
	var sel, by string
	if sc.ServiceID != "" {
		sel, by = fmt.Sprintf(`service_id=%q`, sc.ServiceID), "task, node"
	} else {
		sel, by = fmt.Sprintf(`project=%q,environment=%q`, sc.Project, sc.Environment), "service"
	}
	window := fmt.Sprintf("%ds", max(2*step, 60))
	// Each point summarizes its step: average CPU, peak memory.
	gauge := fmt.Sprintf("%ds", max(step, 20))
	queries := map[string]string{
		"cpu":       fmt.Sprintf(`sum by (%s) (avg_over_time(syncloud_task_cpu_percent{%s}[%s]))`, by, sel, gauge),
		"memory":    fmt.Sprintf(`sum by (%s) (max_over_time(syncloud_task_memory_bytes{%s}[%s]))`, by, sel, gauge),
		"netRx":     fmt.Sprintf(`sum by (%s) (rate(syncloud_task_net_rx_bytes_total{%s}[%s]))`, by, sel, window),
		"netTx":     fmt.Sprintf(`sum by (%s) (rate(syncloud_task_net_tx_bytes_total{%s}[%s]))`, by, sel, window),
		"diskRead":  fmt.Sprintf(`sum by (%s) (rate(syncloud_task_block_read_bytes_total{%s}[%s]))`, by, sel, window),
		"diskWrite": fmt.Sprintf(`sum by (%s) (rate(syncloud_task_block_write_bytes_total{%s}[%s]))`, by, sel, window),
	}
	for name, q := range queries {
		series, err := s.queryRange(ctx, q, res.Start, end, step)
		if err != nil {
			return Result{}, err
		}
		res.Charts[name] = series
	}
	return res, nil
}

func (s *Store) queryRange(ctx context.Context, q string, start, end time.Time, step int) ([]Series, error) {
	return s.queryRangeKey(ctx, q, start, end, step, func(m map[string]string) string {
		if k := m["task"]; k != "" {
			return k
		}
		return m["service"]
	})
}

// queryRangeKey runs a range query, naming each series with key(labels).
func (s *Store) queryRangeKey(ctx context.Context, q string, start, end time.Time, step int, key func(map[string]string) string) ([]Series, error) {
	raw, err := s.queryRangeRaw(ctx, q, start, end, step)
	if err != nil {
		return nil, err
	}
	out := make([]Series, 0, len(raw))
	for _, r := range raw {
		out = append(out, Series{Key: key(r.Labels), Node: r.Labels["node"], Points: r.Points})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// queryRangeRaw runs a range query and returns every series with its labels.
func (s *Store) queryRangeRaw(ctx context.Context, q string, start, end time.Time, step int) ([]Labeled, error) {
	v := url.Values{"query": {q}, "start": {strconv.FormatInt(start.Unix(), 10)}, "end": {strconv.FormatInt(end.Unix(), 10)}, "step": {strconv.Itoa(step) + "s"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url+"/api/v1/query_range?"+v.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, unreachable(err)
	}
	defer resp.Body.Close()
	var body struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("metrics storage: %w", err)
	}
	if body.Status != "success" {
		return nil, fmt.Errorf("metrics query: %s", body.Error)
	}
	out := make([]Labeled, 0, len(body.Data.Result))
	for _, r := range body.Data.Result {
		l := Labeled{Labels: r.Metric, Points: make([][2]float64, 0, len(r.Values))}
		for _, p := range r.Values {
			ts, _ := p[0].(float64)
			str, _ := p[1].(string)
			val, err := strconv.ParseFloat(str, 64)
			if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
				continue
			}
			l.Points = append(l.Points, [2]float64{ts * 1000, val})
		}
		out = append(out, l)
	}
	return out, nil
}
