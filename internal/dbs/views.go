package dbs

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// View is a database as the API shows it.
type View struct {
	ID          string          `json:"id"`
	Project     string          `json:"project"`
	Environment string          `json:"environment"`
	Name        string          `json:"name"`
	Engine      string          `json:"engine"`
	Version     string          `json:"version"`
	Spec        Spec            `json:"spec"`
	State       State           `json:"state"`
	Status      string          `json:"status"` // why the operator is stuck ("" = fine)
	Health      string          `json:"health"` // healthy | degraded | starting | down | data-missing | deleting
	Deleting    bool            `json:"deleting"`
	Host        string          `json:"host"`     // read-write
	ReadHost    string          `json:"readHost"` // read-only
	Port        int             `json:"port"`
	Standalone  bool            `json:"standalone"`
	Network     Network         `json:"network"`
	Public      PublicEndpoint  `json:"public"`
	Members     []Member        `json:"members"`
	Usage       Usage           `json:"usage"`
	Autoscale   AutoscaleStatus `json:"autoscale"`
	// FailoverReady: every sentinel knows every replica and its peers, so a
	// failed primary is replaced (false without replicas).
	FailoverReady bool `json:"failoverReady"`
	// SameNode: the primary and its replicas run on one node (a one-server
	// cluster), so they don't survive losing that node.
	SameNode bool `json:"sameNode"`
	// RegionNote says why a copy in another region could not take over.
	RegionNote string    `json:"regionNote,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// PublicEndpoint is the database as reached from outside the cluster.
type PublicEndpoint struct {
	Enabled bool `json:"enabled"`
	// Available is false when the endpoint cannot work (Reason says why).
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	Host      string `json:"host,omitempty"`
	ReadHost  string `json:"readHost,omitempty"`
	// Port and ReadPort take TLS and, unless RequireTLS, plain connections
	// (zero until assigned). SNIPort is the engine's shared TLS port, where
	// the host name picks the database.
	Port     int `json:"port"`
	ReadPort int `json:"readPort"`
	// PortMode and ReadPortMode: auto (from the range) or chosen.
	PortMode     string `json:"portMode,omitempty"`
	ReadPortMode string `json:"readPortMode,omitempty"`
	SNIPort      int    `json:"sniPort"`
	TLS          bool   `json:"tls"`
	RequireTLS   bool   `json:"requireTls"`
}

// Member is one container of a database.
type Member struct {
	ID     string `json:"id"`
	Name   string `json:"name"` // m0, s1…
	Kind   string `json:"kind"`
	Node   string `json:"node"`
	NodeID string `json:"nodeId"`
	Region string `json:"region,omitempty"`
	Zone   string `json:"zone,omitempty"`
	// MoveTo is the region the settings put this copy in, when it is
	// elsewhere and a server there is free.
	MoveTo   string    `json:"moveTo,omitempty"`
	State    string    `json:"state"`
	IP       string    `json:"ip"`
	Role     string    `json:"role"` // primary | replica | sentinel | ""
	LinkUp   bool      `json:"linkUp"`
	LagBytes int64     `json:"lagBytes"`
	Memory   int64     `json:"usedMemoryBytes"`
	Ops      float64   `json:"opsPerSec"`
	Clients  int64     `json:"clients"`
	CPU      float64   `json:"cpuPercent"`
	Error    string    `json:"error,omitempty"`
	Since    time.Time `json:"createdAt"`
}

// Trouble says what is wrong with a database's members, "" when nothing is.
func (v View) Trouble() string {
	var down, stuck []string
	for _, m := range v.Members {
		switch {
		case m.State != store.TaskRunning || m.Error != "":
			down = append(down, m.Name)
		case m.Role == "replica" && !m.LinkUp:
			stuck = append(stuck, m.Name)
		}
	}
	var out []string
	if len(down) > 0 {
		out = append(out, fmt.Sprintf("%d of %d members not running (%s)", len(down), len(v.Members), strings.Join(down, ", ")))
	}
	for _, name := range stuck {
		out = append(out, "replica "+name+" is not replicating from the primary")
	}
	return strings.Join(out, "; ")
}

// Usage is the primary's latest figures.
type Usage struct {
	UsedMemoryBytes int64 `json:"usedMemoryBytes"`
	MaxMemoryBytes  int64 `json:"maxMemoryBytes"`
	// CPU of every member's container together (100 = one core).
	CPUPercent float64 `json:"cpuPercent"`
	Keys       int64   `json:"keys"` // Valkey
	// OpsPerSec is operations (Valkey) or queries (PostgreSQL) from clients.
	OpsPerSec     float64 `json:"opsPerSec"`
	TxPerSec      float64 `json:"txPerSec"` // PostgreSQL
	Clients       int64   `json:"clients"`  // connections open now
	ActiveClients int64   `json:"activeClients"`
	MaxClients    int64   `json:"maxClients"`
	HitRate       float64 `json:"hitRate"`   // %; -1 before any lookup
	SizeBytes     int64   `json:"sizeBytes"` // on disk (PostgreSQL)
	UptimeSeconds int64   `json:"uptimeSeconds"`
	// Network traffic of every member together, replication and backups
	// included.
	NetInPerSec  float64 `json:"netInBytesPerSec"`
	NetOutPerSec float64 `json:"netOutBytesPerSec"`
}

// View builds a database's API view.
func (m *Manager) View(ctx context.Context, d store.Database) View {
	spec, _ := parseSpec(d.Spec)
	st := parseState(d.State)
	v := View{ID: d.ID, Project: d.Project, Environment: d.Environment, Name: d.Name, Engine: d.Engine, Version: d.Version,
		Spec: spec, State: st, Status: d.Status, Deleting: d.Deleting, Host: Host(d), ReadHost: ReadHost(d), Port: portOf(d),
		Standalone: d.Standalone(), Network: d.ParseNetwork(), Public: m.public(d),
		Members: []Member{}, Autoscale: m.Autoscale(d.ID), CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt}
	members, _ := m.st.DatabaseMembers(ctx, d.ID)
	home := m.homeRegion(ctx, d, spec, st, dataMembers(members))
	v.RegionNote = m.regionNote(ctx, d, spec, st, members)
	dataRunning, data, sentRunning, sents := 0, 0, 0, 0
	primaryUp, primaryProbed := false, false
	sentinelsReady := 0
	var cpu, netIn, netOut float64
	var leader *PGStats
	var leaderMemory int64
	for _, mb := range members {
		x := Member{ID: mb.ID, Name: memberName(mb), Kind: mb.Kind, NodeID: mb.NodeID, State: mb.State, IP: mb.IP, Error: mb.Error, Since: mb.CreatedAt}
		if n, ok := m.nodes.Get(mb.NodeID); ok {
			x.Node, x.Region, x.Zone = n.Name, n.Region, n.Zone
		}
		x.MoveTo = m.moveTo(spec, st, home, members, mb)
		l := m.liveOf(mb.ID)
		if mb.Kind == KindSentinel {
			sents++
			if mb.State == store.TaskRunning {
				sentRunning++
				x.Role = "sentinel"
				if l != nil && l.Error == "" && l.KnownReplicas >= st.Replicas && l.KnownPeers >= Sentinels-1 {
					sentinelsReady++
				}
			}
		} else {
			data++
			if mb.State == store.TaskRunning {
				dataRunning++
			}
			if mb.Ordinal == st.Primary && l != nil {
				primaryProbed = true
			}
			if l != nil && l.Info != nil {
				x.Memory, x.Ops, x.Clients = l.Info.Int("used_memory"), l.Info.Float("instantaneous_ops_per_sec"), l.Info.Int("connected_clients")
				x.CPU, x.LinkUp, x.LagBytes = l.Info.Float("_cpu_percent"), l.LinkUp, l.LagBytes
				x.Role = "replica"
				if l.Role == "master" {
					x.Role = "primary"
				}
				if mb.Ordinal == st.Primary && mb.State == store.TaskRunning && l.Role == "master" {
					primaryUp = true
					hits, misses := l.Info.Float("keyspace_hits"), l.Info.Float("keyspace_misses")
					v.Usage = Usage{UsedMemoryBytes: x.Memory, MaxMemoryBytes: l.Info.Int("maxmemory"), Keys: l.Info.Keys(),
						OpsPerSec: x.Ops, Clients: x.Clients, MaxClients: l.Info.Int("maxclients"), HitRate: -1,
						UptimeSeconds: l.Info.Int("uptime_in_seconds")}
					if hits+misses > 0 {
						v.Usage.HitRate = hits / (hits + misses) * 100
					}
				}
			}
			if d.Engine == EnginePostgres && l != nil && l.Error == "" {
				x.Role, x.LinkUp, x.LagBytes = "replica", l.LinkUp, l.LagBytes
				if l.Role == "master" {
					x.Role, x.LinkUp = "primary", true
					primaryUp = mb.State == store.TaskRunning
				}
			}
			if l != nil && l.Error != "" && x.Error == "" {
				x.Error = l.Error
			}
		}
		// PostgreSQL reports no memory or CPU of its own: use what its
		// container uses. (Valkey's INFO gives the data's own size.)
		if c, ok := m.containerUsage(mb.ID); ok && mb.State == store.TaskRunning {
			if d.Engine == EnginePostgres {
				x.Memory, x.CPU = int64(c.GetMemoryBytes()), c.GetCpuPercent()
			}
			cpu += c.GetCpuPercent()
		}
		if m.Rates != nil && mb.State == store.TaskRunning {
			r := m.Rates(mb.ID)
			netIn, netOut = netIn+r.NetIn, netOut+r.NetOut
		}
		if d.Engine == EnginePostgres && mb.Ordinal == st.Primary && mb.Kind == KindData && mb.State == store.TaskRunning {
			leaderMemory = x.Memory
			if l != nil && l.PG != nil {
				leader = l.PG
				x.Clients, x.Ops = leader.Connections, leader.QPS
			}
		}
		v.Members = append(v.Members, x)
	}
	dataNodes := map[string]bool{}
	for _, x := range v.Members {
		if x.Kind == KindData {
			dataNodes[x.NodeID] = true
		}
	}
	v.SameNode = data > 1 && len(dataNodes) == 1
	if d.Engine == EnginePostgres {
		v.Usage = Usage{UsedMemoryBytes: leaderMemory, MaxMemoryBytes: int64(st.MemoryMiB) << 20, HitRate: -1}
		if s := leader; s != nil {
			v.Usage.Clients, v.Usage.ActiveClients, v.Usage.MaxClients = s.Connections, s.Active, s.MaxConnections
			v.Usage.OpsPerSec, v.Usage.TxPerSec, v.Usage.HitRate = s.QPS, s.TPS, s.HitRate
			v.Usage.SizeBytes, v.Usage.UptimeSeconds = s.SizeBytes, s.UptimeSeconds
		}
	}
	v.Usage.CPUPercent, v.Usage.NetInPerSec, v.Usage.NetOutPerSec = cpu, netIn, netOut
	if d.Engine == EnginePostgres {
		var data []Member
		for _, x := range v.Members {
			if x.Kind == KindData {
				data = append(data, x)
			}
		}
		v.Health = pgHealth(d, st, data, d.CreatedAt)
		if !d.Deleting && !primaryUp && m.dataMissing(d.ID) {
			v.Health = healthDataMissing
		}
		v.FailoverReady = st.Replicas > 0 && v.Health == "healthy"
		return v
	}
	wantSent := 0
	if spec.HasSentinels() {
		wantSent = Sentinels
	}
	switch {
	case d.Deleting:
		v.Health = "deleting"
	case data == 0 || (dataRunning == 0 && time.Since(d.CreatedAt) < 3*time.Minute):
		v.Health = "starting"
	case !primaryUp && !primaryProbed && dataRunning > 0:
		v.Health = "checking" // no probe since the controller started
	case !primaryUp:
		v.Health = "down"
	case dataRunning < 1+st.Replicas || sentRunning < wantSent || sents < wantSent:
		v.Health = "degraded"
	case st.Replicas > 0 && sentinelsReady < wantSent:
		// Up, but Sentinel does not know the whole topology yet (it learns
		// replicas within ~10s): a failover could not happen now.
		v.Health = "degraded"
	default:
		v.Health = "healthy"
	}
	v.FailoverReady = st.Replicas > 0 && wantSent > 0 && sentinelsReady >= wantSent
	return v
}

func (m *Manager) baseDomain() string {
	if m.BaseDomain == nil {
		return ""
	}
	return m.BaseDomain()
}

// public describes the public endpoint.
func (m *Manager) public(d store.Database) PublicEndpoint {
	eng, _ := EngineByName(d.Engine)
	n := d.ParseNetwork()
	p := PublicEndpoint{Enabled: n.Public.Enabled, Port: n.Public.Port, ReadPort: n.Public.ReadPort, SNIPort: eng.Port, TLS: true, RequireTLS: n.Public.RequireTLS}
	if p.Port > 0 {
		p.PortMode = portMode(n.Public.PortMode)
	}
	if p.ReadPort > 0 {
		p.ReadPortMode = portMode(n.Public.ReadPortMode)
	}
	base := m.baseDomain()
	if base == "" {
		p.Reason = "the platform has no base domain yet; public endpoints need one for their certificates"
		return p
	}
	p.Host, p.ReadHost = PublicHost(d, base), PublicReadHost(d, base)
	p.Available = true
	return p
}

// List returns every database's view.
func (m *Manager) List(ctx context.Context) ([]View, error) {
	dbs, err := m.st.ListDatabases(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(dbs))
	for _, d := range dbs {
		out = append(out, m.View(ctx, d))
	}
	return out, nil
}

// Credentials are what clients need to connect.
type Credentials struct {
	Host     string `json:"host"`
	ReadHost string `json:"readHost"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
	Database string `json:"database,omitempty"` // PostgreSQL
	URL      string `json:"url"`                // redis://default:…@host:6379
	ReadURL  string `json:"readUrl"`            // read-only endpoint
	// PublicURL and PublicReadURL reach the database from outside the
	// cluster over TLS (only while the public endpoint is on); the plain
	// ones without TLS (absent when the database requires TLS).
	PublicURL          string `json:"publicUrl,omitempty"`
	PublicReadURL      string `json:"publicReadUrl,omitempty"`
	PublicPlainURL     string `json:"publicPlainUrl,omitempty"`
	PublicPlainReadURL string `json:"publicPlainReadUrl,omitempty"`
	// HAURL (PostgreSQL) lists every member: libpq-compatible clients find
	// the primary themselves, so they follow a failover even while the
	// controller (which moves the endpoints) is down.
	HAURL string `json:"haUrl,omitempty"`
}

// Credentials returns the app user's connection details.
func (m *Manager) Credentials(ctx context.Context, d store.Database) (Credentials, error) {
	sec, err := m.secrets(d)
	if err != nil {
		return Credentials{}, err
	}
	c := Credentials{Host: Host(d), ReadHost: ReadHost(d), Port: portOf(d), Username: "default", Password: sec.Password}
	eng, _ := EngineByName(d.Engine)
	path, publicQuery := "", ""
	if d.Engine == EnginePostgres {
		c.Username, c.Database = pgAppUser, PgDatabase(d)
		path, publicQuery = "/"+c.Database, "?sslmode=require"
	}
	userinfo := url.UserPassword(c.Username, sec.Password).String()
	buildPort := func(scheme, host string, port int) string {
		return scheme + "://" + userinfo + "@" + net.JoinHostPort(host, fmt.Sprint(port)) + path
	}
	build := func(scheme, host string) string { return buildPort(scheme, host, eng.Port) }
	c.URL, c.ReadURL = build(eng.Scheme, c.Host), build(eng.Scheme, c.ReadHost)
	if d.Engine == EnginePostgres {
		members, _ := m.st.DatabaseMembers(ctx, d.ID)
		var hosts []string
		for _, mb := range members {
			if mb.Kind == KindData {
				hosts = append(hosts, net.JoinHostPort(memberHost(d, mb.Kind, mb.Ordinal), fmt.Sprint(PostgresPort)))
			}
		}
		if len(hosts) > 0 {
			c.HAURL = eng.Scheme + "://" + userinfo + "@" + strings.Join(hosts, ",") + path + "?target_session_attrs=read-write"
		}
	}
	if p := m.public(d); p.Enabled && p.Available && p.Port > 0 && p.ReadPort > 0 {
		c.PublicURL, c.PublicReadURL = buildPort(eng.TLSScheme, p.Host, p.Port)+publicQuery, buildPort(eng.TLSScheme, p.ReadHost, p.ReadPort)+publicQuery
		if !p.RequireTLS {
			plainQuery := ""
			if d.Engine == EnginePostgres {
				plainQuery = "?sslmode=disable"
			}
			c.PublicPlainURL, c.PublicPlainReadURL = buildPort(eng.Scheme, p.Host, p.Port)+plainQuery, buildPort(eng.Scheme, p.ReadHost, p.ReadPort)+plainQuery
		}
	}
	return c, nil
}

// Events lists a database's scaling and failover events, newest first,
// older than the event before names when set.
func (m *Manager) Events(ctx context.Context, id string, limit int, before string) ([]store.DatabaseEvent, error) {
	ev, err := m.st.DatabaseEvents(ctx, id, limit, before)
	if ev == nil {
		ev = []store.DatabaseEvent{}
	}
	return ev, err
}

// Tasks lists every database member as a task, for the Tasks page and node
// pages: members run on nodes like service tasks and count as their load.
func (m *Manager) Tasks(ctx context.Context) []workload.TaskView {
	dbs, err := m.st.ListDatabases(ctx)
	if err != nil {
		return nil
	}
	members, err := m.st.AllDatabaseMembers(ctx)
	if err != nil {
		return nil
	}
	desired := map[string]string{}
	for _, mb := range members {
		desired[mb.ID] = mb.Desired
	}
	out := []workload.TaskView{}
	for _, d := range dbs {
		v := m.View(ctx, d)
		for _, x := range v.Members {
			des := desired[x.ID]
			if des != "running" && (x.State == store.TaskStopped || x.State == store.TaskLost || x.State == store.TaskExited || x.State == store.TaskFailed) {
				continue
			}
			since := x.Since
			out = append(out, workload.TaskView{
				ID: x.ID, Project: d.Project, Environment: d.Environment, NodeID: x.NodeID, Node: x.Node,
				Desired: des, State: x.State, IP: x.IP, Error: x.Error, CreatedAt: x.Since, StartedAt: &since,
				Kind: workload.KindDatabase, Database: d.Name, Engine: d.Engine, Member: x.Name, Role: x.Role,
			})
		}
	}
	return out
}

func (m *Manager) containerUsage(taskID string) (*agentv1.TaskMetrics, bool) {
	if m.Containers == nil {
		return nil, false
	}
	return m.Containers(taskID)
}
