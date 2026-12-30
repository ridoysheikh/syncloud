// Package discovery publishes the service directory to every node (§8.1,
// §8.6): stable service VIPs with their backends, and internal DNS records.
package discovery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/mesh"
	"github.com/ridoysheikh/syncloud/internal/secgroup"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/topology"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// Zone is the internal DNS zone.
const Zone = "syncloud.internal"

// VIPAddr maps a VIP index into 10.92.0.0/16.
func VIPAddr(i int) netip.Addr {
	b := mesh.ServiceCIDR.Addr().As4()
	b[2], b[3] = byte(i>>8), byte(i)
	return netip.AddrFrom4(b)
}

var vipPool = store.IndexPool{Kind: "vip", Min: 1, Max: 0xfffe, Skip: func(i int) bool { return i&0xff == 0 || i&0xff == 0xff }}

// ServiceName is a service's DNS name: <service>.<env>.<project>.syncloud.internal.
func ServiceName(sv store.Service) string {
	return sv.Name + "." + sv.Environment + "." + sv.Project + "." + Zone
}

// SearchDomains let tasks use short names within their environment.
func SearchDomains(sv store.Service) []string {
	return []string{sv.Environment + "." + sv.Project + "." + Zone, sv.Project + "." + Zone, Zone}
}

type Manager struct {
	st  *store.Store
	gw  *agentgw.Gateway
	wl  *workload.Manager
	log *slog.Logger
	gen atomic.Uint64

	// Security compiles security groups into the directory (§8.3).
	Security bool
	// Databases adds managed databases' VIPs and names (Phase 12); may be nil.
	Databases Directory
	// Places tells where a node is (Phase 30b); nil = nowhere is known.
	Places func(nodeID string) topology.Place

	mu   sync.Mutex
	last *agentv1.Discovery
	vips map[string]string         // service ID -> VIP
	at   map[string]topology.Place // task IP -> its node's place
	// placed is each node's place at the last publish.
	placed map[string]topology.Place
	kick   chan struct{}
}

// Directory contributes VIPs and DNS records from outside services.
type Directory interface {
	Directory(ctx context.Context, vip func(index int) string, pool store.IndexPool, cooldown time.Duration) ([]*agentv1.VirtualService, []*agentv1.DNSRecord)
}

func NewManager(st *store.Store, gw *agentgw.Gateway, wl *workload.Manager, log *slog.Logger) *Manager {
	m := &Manager{st: st, gw: gw, wl: wl, log: log, vips: map[string]string{}, kick: make(chan struct{}, 1)}
	m.gen.Store(uint64(time.Now().UnixNano()))
	return m
}

// Kick asks for a rebuild (debounced).
func (m *Manager) Kick() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

func (m *Manager) Hooks() agentgw.Hooks {
	return agentgw.Hooks{OnConnect: func(c agentgw.Conn) {
		m.mu.Lock()
		x := directory{d: m.last, at: m.at}
		m.mu.Unlock()
		if x.d != nil {
			m.send(c.Node.ID, x)
		}
	}}
}

// Records returns the DNS records last published (§8.1).
func (m *Manager) Records() []*agentv1.DNSRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.last.GetRecords()
}

// Backends returns how many running backends each VIP has, by service ID.
func (m *Manager) Backends() map[string]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]int{}
	for _, vs := range m.last.GetServices() {
		n := 0
		for _, p := range vs.GetPorts() {
			n = max(n, len(p.GetBackends()))
		}
		out["svc_"+vs.GetId()] = n
	}
	return out
}

// VIP returns a service's virtual IP ("" before the first build).
func (m *Manager) VIP(serviceID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.vips[serviceID]
}

// Run rebuilds on Kick (at most every 300ms) and every 30s.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	m.publish(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.kick:
			time.Sleep(300 * time.Millisecond) // coalesce bursts of task changes
		case <-t.C:
		}
		m.publish(ctx)
	}
}

func (m *Manager) publish(ctx context.Context) {
	x, vips, err := m.build(ctx)
	if err != nil {
		m.log.Error("build service directory", "err", err)
		return
	}
	nodes, err := m.st.ListNodes(ctx)
	if err != nil {
		return
	}
	placed := map[string]topology.Place{}
	for _, n := range nodes {
		placed[n.ID] = m.place(n.ID)
	}
	d := x.d
	m.mu.Lock()
	// A node or a task that moved changes what nodes get, too.
	same := m.last != nil && proto.Equal(withoutGen(m.last), withoutGen(d)) &&
		maps.Equal(m.at, x.at) && maps.Equal(m.placed, placed)
	if !same {
		d.Generation = m.gen.Add(1)
		m.last, m.at, m.placed = d, x.at, placed
	}
	m.vips = vips
	m.mu.Unlock()
	if same {
		return
	}
	for _, n := range nodes {
		m.send(n.ID, x)
	}
}

func (m *Manager) place(nodeID string) topology.Place {
	if m.Places == nil {
		return topology.Place{}
	}
	return m.Places(nodeID)
}

func withoutGen(d *agentv1.Discovery) *agentv1.Discovery {
	c := proto.Clone(d).(*agentv1.Discovery)
	c.Generation = 0
	return c
}

func (m *Manager) send(nodeID string, x directory) {
	d := x.near(m.place(nodeID))
	err := m.gw.Send(nodeID, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_Discovery{Discovery: d}})
	if err != nil && !errors.Is(err, agentgw.ErrNotConnected) {
		m.log.Warn("send service directory", "node", nodeID, "err", err)
	}
}

// build computes the directory from the database.
func (m *Manager) build(ctx context.Context) (directory, map[string]string, error) {
	d := &agentv1.Discovery{}
	x := directory{d: d, at: map[string]topology.Place{}}
	vips := map[string]string{}
	svcs, err := m.st.ListServices(ctx)
	if err != nil {
		return directory{}, nil, err
	}
	tasks, err := m.st.ActiveTasks(ctx)
	if err != nil {
		return directory{}, nil, err
	}
	running := map[string][]store.Task{}
	for _, t := range tasks {
		if t.IP != "" && m.wl.Serving(ctx, t) {
			running[t.ServiceID] = append(running[t.ServiceID], t)
			x.at[t.IP] = m.place(t.NodeID)
		}
	}
	now := time.Now()
	for _, sv := range svcs {
		if sv.Deleting {
			continue
		}
		spec, err := m.wl.SpecFor(ctx, sv.ID, sv.Revision)
		if err != nil {
			continue
		}
		var ips []string
		for _, t := range running[sv.ID] {
			ips = append(ips, t.IP)
		}
		sort.Strings(ips)
		d.Records = append(d.Records, &agentv1.DNSRecord{Name: "tasks." + ServiceName(sv), Ips: ips})
		if len(spec.Ports) == 0 {
			continue // no ports: no VIP, only the tasks record
		}
		idx, err := m.st.EnsureServiceVIP(ctx, sv.ID, vipPool, mesh.Cooldown, now)
		if err != nil {
			m.log.Error("allocate VIP", "service", sv.ID, "err", err)
			continue
		}
		vip := VIPAddr(idx).String()
		vips[sv.ID] = vip
		d.Records = append(d.Records, &agentv1.DNSRecord{Name: ServiceName(sv), Ips: []string{vip}})
		vs := &agentv1.VirtualService{Id: strings.TrimPrefix(sv.ID, "svc_"), Vip: vip}
		for _, p := range spec.Ports {
			proto := "tcp"
			if p.Protocol == "udp" {
				proto = "udp"
			}
			vp := &agentv1.VirtualPort{Protocol: proto, Port: uint32(p.Container)}
			for _, t := range running[sv.ID] {
				port := p.Container
				if t.Revision != sv.Revision {
					if old, err := m.wl.SpecFor(ctx, sv.ID, t.Revision); err == nil {
						for _, op := range old.Ports {
							if op.Name == p.Name {
								port = op.Container
							}
						}
					}
				}
				vp.Backends = append(vp.Backends, fmt.Sprintf("%s:%d", t.IP, port))
			}
			sort.Strings(vp.Backends)
			vs.Ports = append(vs.Ports, vp)
		}
		d.Services = append(d.Services, vs)
	}
	if m.Databases != nil {
		svcs, recs := m.Databases.Directory(ctx, func(i int) string { return VIPAddr(i).String() }, vipPool, mesh.Cooldown)
		d.Services = append(d.Services, svcs...)
		d.Records = append(d.Records, recs...)
		// Where the database members are: reads go to the nearest one too.
		if p, ok := m.Databases.(interface {
			MemberNodes(context.Context) map[string]string
		}); ok {
			for ip, node := range p.MemberNodes(ctx) {
				x.at[ip] = m.place(node)
			}
		}
	}
	nets, err := m.st.ListNodeNetworks(ctx)
	if err != nil {
		return directory{}, nil, err
	}
	for _, n := range nets {
		d.Records = append(d.Records, &agentv1.DNSRecord{Name: n.NodeName + ".node." + Zone, Ips: []string{mesh.MeshAddr(n.MeshIndex).String()}})
	}
	sort.Slice(d.Records, func(i, j int) bool { return d.Records[i].Name < d.Records[j].Name })
	if m.Security {
		model, err := secgroup.Load(ctx, m.st)
		if err != nil {
			return directory{}, nil, fmt.Errorf("security groups: %w", err)
		}
		d.Security = secgroup.Compile(model)
	}
	return x, vips, nil
}
