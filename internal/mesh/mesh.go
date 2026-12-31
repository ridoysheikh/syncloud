// Package mesh allocates node addresses and subnets and sends agents the mesh.
package mesh

import (
	"context"
	"errors"
	"fmt"
	"github.com/ridoysheikh/syncloud/internal/ingress"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/events"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Address plan.
var (
	MeshCIDR      = netip.MustParsePrefix("10.90.0.0/16")
	ContainerCIDR = netip.MustParsePrefix("10.91.0.0/16")
	ServiceCIDR   = netip.MustParsePrefix("10.92.0.0/16")
)

const (
	// ListenPort is the WireGuard UDP port on every node.
	ListenPort = 51820
	// ControllerNode always gets mesh index 1 (10.90.0.1).
	ControllerNode = "ctl-0"
	// Cooldown keeps released indexes out of the pool.
	Cooldown = time.Hour
	// TopicUpdated carries a NodeView when a node's mesh state changes.
	TopicUpdated = "mesh.updated"
)

// MeshAddr maps a mesh index to its address (10.90.hi.lo).
func MeshAddr(i int) netip.Addr {
	b := MeshCIDR.Addr().As4()
	b[2], b[3] = byte(i>>8), byte(i)
	return netip.AddrFrom4(b)
}

// Subnet maps a subnet index to its /24 (10.91.i.0/24).
func Subnet(i int) netip.Prefix {
	b := ContainerCIDR.Addr().As4()
	b[2] = byte(i)
	return netip.PrefixFrom(netip.AddrFrom4(b), 24)
}

func meshPool(nodeName string) store.IndexPool {
	p := store.IndexPool{Kind: "mesh", Min: 2, Max: 0xfffe, Skip: func(i int) bool { return i&0xff == 0 || i&0xff == 0xff }}
	if nodeName == ControllerNode {
		p.Min, p.Prefer = 1, 1
	}
	return p
}

var subnetPool = store.IndexPool{Kind: "subnet", Min: 1, Max: 254}

// PeerView is one peer link as reported by an agent.
type PeerView struct {
	NodeID        string     `json:"nodeId"`
	Name          string     `json:"name"`
	Endpoint      string     `json:"endpoint"`
	LastHandshake *time.Time `json:"lastHandshake"`
	RxBytes       uint64     `json:"rxBytes"`
	TxBytes       uint64     `json:"txBytes"`
	RTTMillis     float64    `json:"rttMs"`
}

// NodeView is a node's mesh state for the API.
type NodeView struct {
	NodeID          string     `json:"nodeId"`
	Name            string     `json:"name"`
	Address         string     `json:"address"`
	Subnet          string     `json:"subnet"`
	Endpoint        string     `json:"endpoint"`
	PublicKey       string     `json:"publicKey"`
	Mode            string     `json:"mode"`
	Generation      uint64     `json:"generation"`
	AppliedGen      uint64     `json:"appliedGeneration"`
	Error           string     `json:"error"`
	FirewallPending bool       `json:"firewallPending"`
	Drift           uint64     `json:"driftCorrections"`
	Peers           []PeerView `json:"peers"`
	StatusUpdatedAt *time.Time `json:"statusUpdatedAt"`
}

// PublicIP returns the controller's public address (for ctl-0's endpoint).
type PublicIP func(ctx context.Context) (string, error)

// ConfirmTimeout is how long an agent waits for the controller to confirm a
// firewall change before rolling it back.
const ConfirmTimeout = 60

// Options configure the firewall rules the controller adds by itself.
type Options struct {
	// Controllers are the servers that run a controller, the leader and its
	// standbys (nil: ctl-0 alone). Leader is where it leads ("": ctl-0).
	Controllers func() []string
	Leader      string
	// ControllerPorts are opened to everyone on ctl-0 (HTTP, HTTPS, agent gateway).
	ControllerPorts []string
	// ControllerDNSPorts are opened to everyone on ctl-0 over both UDP and TCP:
	// SynCloud's own ACME challenge DNS server (port 53), so a domain's
	// _acme-challenge CNAME works without anyone editing the firewall.
	ControllerDNSPorts []string
	// IsNameServer reports nodes a subdomain is delegated to:
	// they take DNS queries from anyone.
	IsNameServer func(nodeName string) bool
	// Firewall turns the host firewall on.
	Firewall bool
	// IsEdge reports edge nodes, which open HTTP and HTTPS.
	IsEdge func(nodeID string) bool
	// Host adds the locked-down firewall's parts for a node: the
	// SSH rule, guards and blocks. clusterSources are the nodes' addresses.
	Host func(nodeName string, clusterSources []string) ([]*agentv1.FirewallRule, []*agentv1.FirewallGuard, []*agentv1.FirewallBlock)
	// IsIngress reports nodes a project chose as load balancers.
	IsIngress func(nodeName string) bool
	// PublicPorts are extra ports Traefik serves on controller and edge nodes.
	PublicPorts func() []PublicPort
	// EdgeUpstream is the controller's URL on the private network, from which
	// agents fetch their Traefik's configuration.
	EdgeUpstream string
	// ExtraAddresses are the floating IPs each node holds, by node ID.
	ExtraAddresses func() map[string][]netip.Addr
}

// leader is the node the controller leads on.
func (o Options) leader() string {
	if o.Leader != "" {
		return o.Leader
	}
	return ControllerNode
}

// runsController reports a server that serves as controller, now or after a
// takeover.
func (o Options) runsController(node string) bool {
	if node == o.leader() {
		return true
	}
	if o.Controllers == nil {
		return false
	}
	return slices.Contains(o.Controllers(), node)
}

// PublicPort is a port the host firewall opens on the controller and edge
// nodes.
type PublicPort struct {
	Port     string // number or range
	Protocol string // tcp (default) or udp
	Sources  []string
	// Kind names the rule ("database", "service").
	Kind string
	// Name says whose port it is, on the node's Firewall page.
	Name string
	// Node opens the port on that node alone, whatever its role (a
	// host-network task listens there).
	Node string
	// Ingress is where the port is served (nil: the controller and edges).
	Ingress *ingress.Target
}

// openOn reports whether the port is open on a node: platform nodes (the
// controller and edge pools) open the default ingress's ports.
func (p PublicPort) openOn(node string, platform bool) bool {
	if p.Node != "" {
		return false // opened on that node alone
	}
	if p.Ingress == nil {
		return platform
	}
	return p.Ingress.Served(node, platform)
}

type Manager struct {
	st       *store.Store
	gw       *agentgw.Gateway
	bus      *events.Bus
	log      *slog.Logger
	publicIP PublicIP
	opts     Options
	gen      atomic.Uint64

	mu      sync.Mutex
	status  map[string]*agentv1.NetworkStatus // by node ID
	seen    map[string]time.Time
	members map[string]bool // nodes whose agent runs mesh networking
}

func NewManager(st *store.Store, gw *agentgw.Gateway, bus *events.Bus, log *slog.Logger, publicIP PublicIP, opts Options) *Manager {
	m := &Manager{st: st, gw: gw, bus: bus, log: log, publicIP: publicIP, opts: opts, status: map[string]*agentv1.NetworkStatus{}, seen: map[string]time.Time{}, members: map[string]bool{}}
	m.gen.Store(uint64(time.Now().UnixNano())) // increases across restarts
	return m
}

func (m *Manager) Hooks() agentgw.Hooks {
	return agentgw.Hooks{OnConnect: m.onConnect, OnHeartbeat: m.onHeartbeat}
}

// Run rebroadcasts when nodes are removed.
func (m *Manager) Run(ctx context.Context) {
	sub := m.bus.Subscribe(16, "node.removed")
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-sub.C:
			if !ok {
				return
			}
			m.broadcast(ctx, "")
		}
	}
}

func (m *Manager) onConnect(c agentgw.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err := m.st.AllocateNodeNetwork(ctx, c.Node.ID, meshPool(c.Node.Name), subnetPool, Cooldown, time.Now())
	if err != nil {
		m.log.Error("allocate mesh addresses", "node", c.Node.Name, "err", err)
		return
	}
	info := c.Hello.GetInfo()
	key := info.GetWireguardPublicKey()
	m.mu.Lock()
	m.members[c.Node.ID] = key != ""
	if key == "" {
		delete(m.status, c.Node.ID)
	}
	m.mu.Unlock()
	if key == "" {
		m.log.Warn("agent has no WireGuard key; it is not part of the mesh", "node", c.Node.Name)
		return
	}
	host := info.GetAdvertiseAddress()
	if host == "" {
		host = c.Remote
	}
	if ip, err := netip.ParseAddr(host); err == nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		host = "" // the local agent: peers need the controller's public address
		if m.publicIP != nil {
			host, _ = m.publicIP(ctx)
		}
	}
	endpoint := ""
	if host != "" {
		endpoint = net.JoinHostPort(host, fmt.Sprint(ListenPort))
	}
	// Connected over the private network (after a take-over): that address is
	// inside the tunnel, so the outside one known before stays.
	if ip, err := netip.ParseAddr(host); err == nil && MeshCIDR.Contains(ip.Unmap()) {
		nn, err := m.st.NodeNetwork(ctx, c.Node.ID)
		if err != nil {
			m.log.Error("read the node's endpoint", "node", c.Node.Name, "err", err)
			return
		}
		endpoint = nn.Endpoint
	}
	changed, err := m.st.SetNodeWireGuard(ctx, c.Node.ID, key, endpoint, time.Now())
	if err != nil {
		m.log.Error("store WireGuard key", "node", c.Node.Name, "err", err)
		return
	}
	if changed {
		m.log.Info("mesh member updated", "node", c.Node.Name, "endpoint", endpoint)
		m.broadcast(ctx, "")
	} else {
		m.broadcast(ctx, c.Node.ID)
	}
}

// Changed re-sends every node its configuration (e.g. after a firewall
// policy change).
func (m *Manager) Changed(ctx context.Context) { m.broadcast(ctx, "") }

// broadcast sends every connected node (or only onlyID) its mesh view.
func (m *Manager) broadcast(ctx context.Context, onlyID string) {
	all, err := m.st.ListNodeNetworks(ctx)
	if err != nil {
		m.log.Error("list mesh members", "err", err)
		return
	}
	policies, err := m.st.ListFirewallPolicies(ctx)
	if err != nil {
		m.log.Error("list firewall policies", "err", err)
		return
	}
	gen := m.gen.Add(1)
	extra := m.extraAddresses()
	for _, self := range all {
		if onlyID != "" && self.NodeID != onlyID {
			continue
		}
		cfg := m.config(self, all, policies, gen, extra)
		err := m.gw.Send(self.NodeID, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_Network{Network: cfg}})
		if err != nil && !errors.Is(err, agentgw.ErrNotConnected) {
			m.log.Warn("send mesh config", "node", self.NodeName, "err", err)
		}
	}
}

func (m *Manager) extraAddresses() map[string][]netip.Addr {
	if m.opts.ExtraAddresses == nil {
		return nil
	}
	return m.opts.ExtraAddresses()
}

// config is everything one node is told.
func (m *Manager) config(self store.NodeNetwork, all []store.NodeNetwork, policies []store.FirewallPolicy, gen uint64, extra map[string][]netip.Addr) *agentv1.NetworkConfig {
	cfg := ConfigFor(self, all, gen)
	cfg.EdgeUpstream = m.opts.EdgeUpstream
	if m.opts.Firewall {
		cfg.Firewall = FirewallFor(self, all, policies, m.opts)
	}
	for _, a := range extra[self.NodeID] {
		cfg.ExtraAddresses = append(cfg.ExtraAddresses, a.String())
	}
	return cfg
}

// ConfigFor builds self's view: every other member with a key is a peer.
func ConfigFor(self store.NodeNetwork, all []store.NodeNetwork, gen uint64) *agentv1.NetworkConfig {
	cfg := &agentv1.NetworkConfig{
		Generation:      gen,
		NodeAddress:     netip.PrefixFrom(MeshAddr(self.MeshIndex), MeshCIDR.Bits()).String(),
		ContainerSubnet: Subnet(self.SubnetIndex).String(),
		ListenPort:      ListenPort,
		MeshCidr:        MeshCIDR.String(),
		ContainerCidr:   ContainerCIDR.String(),
		ServiceCidr:     ServiceCIDR.String(),
	}
	for _, p := range all {
		if p.NodeID == self.NodeID || p.PublicKey == "" {
			continue
		}
		cfg.Peers = append(cfg.Peers, &agentv1.Peer{
			NodeId: p.NodeID, Name: p.NodeName, PublicKey: p.PublicKey, Endpoint: p.Endpoint,
			AllowedIps: []string{netip.PrefixFrom(MeshAddr(p.MeshIndex), 32).String(), Subnet(p.SubnetIndex).String()},
		})
	}
	return cfg
}

// FirewallFor builds a node's host firewall: built-in rules plus every
// policy that targets it.
func FirewallFor(self store.NodeNetwork, all []store.NodeNetwork, policies []store.FirewallPolicy, opts Options) *agentv1.Firewall {
	fw := &agentv1.Firewall{ConfirmTimeoutSeconds: ConfirmTimeout}
	for _, n := range all {
		if n.NodeID == self.NodeID || n.Endpoint == "" {
			continue
		}
		if host, _, err := net.SplitHostPort(n.Endpoint); err == nil {
			fw.ClusterSources = append(fw.ClusterSources, host)
		}
	}
	var public []PublicPort
	if opts.PublicPorts != nil {
		public = opts.PublicPorts()
	}
	rule := func(prefix string, p PublicPort) *agentv1.FirewallRule {
		proto := p.Protocol
		if proto == "" {
			proto = "tcp"
		}
		kind := p.Kind
		if kind == "" {
			kind = "database"
		}
		desc := "public databases (built-in)"
		if kind == "service" {
			desc = "public service port (built-in)"
		}
		if p.Name != "" {
			desc = p.Name
		}
		return &agentv1.FirewallRule{Id: "builtin:" + prefix + kind + "-" + proto + "-" + p.Port, Protocol: proto, Ports: p.Port, Sources: p.Sources, Description: desc}
	}
	if opts.IsNameServer != nil && opts.IsNameServer(self.NodeName) {
		for _, proto := range []string{"udp", "tcp"} {
			fw.Rules = append(fw.Rules, &agentv1.FirewallRule{Id: "builtin:nameserver-" + proto + "-53", Protocol: proto, Ports: "53", Description: "name server for the delegated subdomain (built-in)"})
		}
	}
	if opts.runsController(self.NodeName) {
		for _, p := range opts.ControllerPorts {
			fw.Rules = append(fw.Rules, &agentv1.FirewallRule{Id: "builtin:controller-" + p, Protocol: "tcp", Ports: p, Description: "controller (built-in)"})
		}
		for _, p := range opts.ControllerDNSPorts {
			for _, proto := range []string{"udp", "tcp"} {
				fw.Rules = append(fw.Rules, &agentv1.FirewallRule{Id: "builtin:dns-" + proto + "-" + p, Protocol: proto, Ports: p, Description: "ACME challenge DNS server (built-in)"})
			}
		}
		for _, p := range public {
			if p.openOn(self.NodeName, true) {
				fw.Rules = append(fw.Rules, rule("", p))
			}
		}
	} else {
		edge := opts.IsEdge != nil && opts.IsEdge(self.NodeID)
		lb := opts.IsIngress != nil && opts.IsIngress(self.NodeName)
		if edge || lb {
			desc := "edge node (built-in)"
			if !edge {
				desc = "project load balancer (built-in)"
			}
			for _, p := range []string{"80", "443"} {
				fw.Rules = append(fw.Rules, &agentv1.FirewallRule{Id: "builtin:edge-" + p, Protocol: "tcp", Ports: p, Description: desc})
			}
			for _, p := range public {
				if p.openOn(self.NodeName, edge) {
					fw.Rules = append(fw.Rules, rule("edge-", p))
				}
			}
		}
	}
	for _, p := range public {
		if p.Node != "" && p.Node == self.NodeName {
			fw.Rules = append(fw.Rules, rule("node-", p))
		}
	}
	if opts.Host != nil {
		rules, guards, blocks := opts.Host(self.NodeName, fw.ClusterSources)
		fw.Rules = append(fw.Rules, rules...)
		fw.Guards, fw.Blocks = guards, blocks
	}
	// Nothing outside SynCloud opens a way in: forwarded connections from
	// public interfaces are dropped.
	fw.SealForward = true
	for _, p := range policies {
		if !p.AppliesTo(self.NodeID) {
			continue
		}
		for i, r := range p.Rules {
			fw.Rules = append(fw.Rules, &agentv1.FirewallRule{
				Id: fmt.Sprintf("%s:%d", p.ID, i), Protocol: r.Protocol, Ports: r.Ports, Sources: r.Sources, Description: r.Description,
			})
		}
	}
	return fw
}

// NodeConfig returns the configuration a node would get now (for the
// effective-rules view).
func (m *Manager) NodeConfig(ctx context.Context, nodeID string) (*agentv1.NetworkConfig, error) {
	all, err := m.st.ListNodeNetworks(ctx)
	if err != nil {
		return nil, err
	}
	policies, err := m.st.ListFirewallPolicies(ctx)
	if err != nil {
		return nil, err
	}
	for _, self := range all {
		if self.NodeID == nodeID {
			cfg := ConfigFor(self, all, m.gen.Load())
			if m.opts.Firewall {
				cfg.Firewall = FirewallFor(self, all, policies, m.opts)
			}
			return cfg, nil
		}
	}
	return nil, store.ErrNotFound
}

func (m *Manager) onHeartbeat(node store.Node, hb *agentv1.Heartbeat) {
	ns := hb.GetNetwork()
	if ns == nil {
		return
	}
	if ns.GetFirewallPending() {
		// The heartbeat itself proves the controller still hears the node.
		_ = m.gw.Send(node.ID, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_ConfirmNetwork{ConfirmNetwork: &agentv1.ConfirmNetwork{Generation: ns.GetGeneration()}}})
	}
	m.mu.Lock()
	m.status[node.ID] = ns
	m.seen[node.ID] = time.Now().UTC()
	m.mu.Unlock()
}

// IsMember reports whether the node's agent runs mesh networking.
func (m *Manager) IsMember(nodeID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.members[nodeID]
}

// NetworkReady returns why tasks cannot be placed on the node (nil: they can):
// either it is not a mesh member (single-node development), or its network has
// been applied.
func (m *Manager) NetworkReady(nodeID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.members[nodeID] {
		return nil
	}
	st := m.status[nodeID]
	if st.GetGeneration() > 0 {
		return nil
	}
	if st.GetError() != "" {
		return fmt.Errorf("network not ready: %s", st.GetError())
	}
	return errors.New("network not ready")
}

// Problem is what the node's agent last failed at ("" nothing).
func (m *Manager) Problem(nodeID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.members[nodeID] {
		return ""
	}
	return m.status[nodeID].GetError()
}

// List returns every member's mesh state.
func (m *Manager) List(ctx context.Context) ([]NodeView, error) {
	all, err := m.st.ListNodeNetworks(ctx)
	if err != nil {
		return nil, err
	}
	byKey := map[string]store.NodeNetwork{}
	for _, n := range all {
		byKey[n.PublicKey] = n
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]NodeView, 0, len(all))
	for _, n := range all {
		v := NodeView{
			NodeID: n.NodeID, Name: n.NodeName, Address: MeshAddr(n.MeshIndex).String(), Subnet: Subnet(n.SubnetIndex).String(),
			Endpoint: n.Endpoint, PublicKey: n.PublicKey, Generation: m.gen.Load(), Peers: []PeerView{},
		}
		if st := m.status[n.NodeID]; st != nil {
			seen := m.seen[n.NodeID]
			v.Mode, v.AppliedGen, v.Error, v.StatusUpdatedAt = st.GetMode(), st.GetGeneration(), st.GetError(), &seen
			v.FirewallPending, v.Drift = st.GetFirewallPending(), st.GetDriftCorrections()
			for _, p := range st.GetPeers() {
				pv := PeerView{Endpoint: p.GetEndpoint(), RxBytes: p.GetRxBytes(), TxBytes: p.GetTxBytes(), RTTMillis: p.GetRttMs()}
				if peer, ok := byKey[p.GetPublicKey()]; ok {
					pv.NodeID, pv.Name = peer.NodeID, peer.NodeName
				}
				if t := p.GetLastHandshakeUnix(); t > 0 {
					at := time.Unix(t, 0).UTC()
					pv.LastHandshake = &at
				}
				v.Peers = append(v.Peers, pv)
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// PathTo describes the controller's WireGuard link to a node, for messages
// about tasks the controller cannot reach ("" when unknown).
func (m *Manager) PathTo(ctx context.Context, nodeID string) string {
	all, err := m.st.ListNodeNetworks(ctx)
	if err != nil {
		return ""
	}
	var ctl, target store.NodeNetwork
	for _, n := range all {
		if n.NodeName == m.opts.leader() {
			ctl = n
		}
		if n.NodeID == nodeID {
			target = n
		}
	}
	switch {
	case target.NodeID == "":
		return "the node is not part of the private network"
	case target.NodeID == ctl.NodeID:
		return "" // a task on the controller's own node
	case ctl.NodeID == "":
		return "the controller's node is not part of the private network"
	case target.PublicKey == "":
		return target.NodeName + " has no WireGuard key yet"
	}
	m.mu.Lock()
	st := m.status[ctl.NodeID]
	m.mu.Unlock()
	if st == nil {
		return "the controller's own agent reports no network status"
	}
	if st.GetError() != "" {
		return "the controller's network is not applied: " + st.GetError()
	}
	for _, p := range st.GetPeers() {
		if p.GetPublicKey() != target.PublicKey {
			continue
		}
		ep := p.GetEndpoint()
		if ep == "" {
			ep = target.Endpoint
		}
		hs := "no WireGuard handshake yet"
		if t := p.GetLastHandshakeUnix(); t > 0 {
			hs = fmt.Sprintf("last WireGuard handshake %s ago", time.Since(time.Unix(t, 0)).Round(time.Second))
		}
		addr := MeshAddr(target.MeshIndex)
		// The agent connects to each peer's mesh address every heartbeat: a
		// live check of the tunnel itself (0 = no answer).
		if p.GetRttMs() == 0 {
			return fmt.Sprintf("the controller's node cannot reach %s's mesh address %s through WireGuard either (%s, endpoint %s): the tunnel is down; check that UDP %d is open both ways between the nodes' public addresses (cloud firewall or security group) and that the endpoint is the node's reachable address",
				target.NodeName, addr, hs, ep, ListenPort)
		}
		return fmt.Sprintf("the WireGuard tunnel to %s works (%s reaches %s in %.1f ms, %s), so the probe is lost between %s's host and the container: check the app listens on 0.0.0.0 and the node's forwarding (Docker's firewall rules, rp_filter)",
			target.NodeName, m.opts.leader(), addr, p.GetRttMs(), hs, target.NodeName)
	}
	return fmt.Sprintf("the controller has no WireGuard peer for %s (endpoint %q)", target.NodeName, target.Endpoint)
}

// Distances are the measured round trips between nodes, by ID: each node
// times its peers' mesh addresses.
func Distances(views []NodeView) map[[2]string]time.Duration {
	out := map[[2]string]time.Duration{}
	for _, v := range views {
		for _, p := range v.Peers {
			if p.NodeID != "" && p.RTTMillis > 0 {
				out[[2]string{v.NodeID, p.NodeID}] = time.Duration(p.RTTMillis * float64(time.Millisecond))
			}
		}
	}
	return out
}
