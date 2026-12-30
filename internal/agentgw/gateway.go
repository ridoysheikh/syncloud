// Package agentgw is the controller's gRPC endpoint for agents (§12). Agents
// authenticate with client certificates issued by the internal CA; the node
// identity is the certificate's CommonName, checked against the nodes table
// (so deleting a node revokes its certificate).
package agentgw

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/pki"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Hooks let other controller components react to agents. Hooks run on the
// stream's goroutine and must not block.
type Hooks struct {
	// OnConnect runs after the Welcome, with the node's Hello (including its
	// container snapshot) and the IP address it connected from.
	OnConnect func(c Conn)
	// OnTaskStatus runs for every task status the agent reports.
	OnTaskStatus func(node store.Node, s *agentv1.TaskStatus)
	// OnTaskEvent runs for every step of a task the agent reports.
	OnTaskEvent func(node store.Node, e *agentv1.TaskEvent)
	// OnHeartbeat runs for every heartbeat.
	OnHeartbeat func(node store.Node, hb *agentv1.Heartbeat)
	// OnDisconnect runs when the stream ends.
	OnDisconnect func(node store.Node)
	// OnLogs runs for every batch of container output.
	OnLogs func(node store.Node, b *agentv1.LogBatch)
	// OnExecOutput runs for output of interactive exec sessions.
	OnExecOutput func(node store.Node, o *agentv1.ExecOutput)
	// OnUpgradeResult runs when an agent reports a failed self-upgrade.
	OnUpgradeResult func(node store.Node, r *agentv1.UpgradeResult)
	// OnDockerReply runs for answers to Docker requests (node management).
	OnDockerReply func(node store.Node, r *agentv1.DockerReply)
	// OnProbeReply runs for answers to address tests (Phase 30c).
	OnProbeReply func(node store.Node, r *agentv1.ProbeReply)
	// OnRttReport runs for a load balancer's measured times (Phase 30e).
	OnRttReport func(node store.Node, r *agentv1.RttReport)
}

type Gateway struct {
	allow  func(store.Node) bool
	follow func(context.Context) *agentv1.FollowAddress
	agentv1.UnimplementedAgentGatewayServiceServer
	st       *store.Store
	registry *nodes.Registry
	log      *slog.Logger
	hooks    []Hooks
	ca       *pki.CA
	// leadership is the election's state, nil with a single controller.
	leadership func() (uint64, bool)
	// services share the gateway's port and client certificates.
	services []func(grpc.ServiceRegistrar)
	// endpoints lists the gateway addresses sent to a node on connect (nil: none).
	endpoints func(store.Node) []*agentv1.GatewayEndpoint

	mu       sync.Mutex
	sessions map[string]*session // by node ID
}

type session struct {
	node store.Node
	send chan *agentv1.ConnectResponse
	// drop is closed to end the stream.
	drop     chan struct{}
	dropOnce sync.Once
}

func newSession(n store.Node) *session {
	return &session{node: n, send: make(chan *agentv1.ConnectResponse, 64), drop: make(chan struct{})}
}

// Disconnect ends the streams of the nodes drop names; admit decides whether
// they may come back.
func (g *Gateway) Disconnect(drop func(store.Node) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, s := range g.sessions {
		if drop(s.node) {
			s.dropOnce.Do(func() { close(s.drop) })
		}
	}
}

var ErrNotConnected = errors.New("node is not connected")

func New(st *store.Store, registry *nodes.Registry, log *slog.Logger) *Gateway {
	return &Gateway{st: st, registry: registry, log: log, sessions: map[string]*session{}}
}

// SetAllow limits which nodes may connect (a recovery drill, and a controller
// that handed the cluster over, take only the local one).
func (g *Gateway) SetAllow(allow func(store.Node) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.allow = allow
}

// SetLeadership tells agents the epoch of this leader, and a standby tells
// them to look elsewhere (nil: a single controller).
func (g *Gateway) SetLeadership(f func() (epoch uint64, leads bool)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.leadership = f
}

func (g *Gateway) election() (epoch uint64, leads bool) {
	g.mu.Lock()
	f := g.leadership
	g.mu.Unlock()
	if f == nil {
		return 0, true
	}
	return f()
}

// Register adds a service to the gateway's server, before it starts.
func (g *Gateway) Register(add func(grpc.ServiceRegistrar)) { g.services = append(g.services, add) }

// admit refuses a node that may not connect now. It asks the agent to try
// again: it has not been removed.
func (g *Gateway) admit(n store.Node) error {
	g.mu.Lock()
	allow := g.allow
	g.mu.Unlock()
	if allow != nil && !allow(n) {
		return status.Error(codes.Unavailable, "this controller takes no workers now (a rehearsal, or the cluster has moved)")
	}
	return nil
}

// SetFollow sets what agents are told so that they find the controller again
// if it moves; nil from f means nothing to tell.
func (g *Gateway) SetFollow(f func(context.Context) *agentv1.FollowAddress) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.follow = f
}

// followRefresh renews the agents' links well before they end.
const followRefresh = 24 * time.Hour

// followSoon is the wait when there is nothing to tell yet (just after a
// start, or no recovery storage yet).
const followSoon = 30 * time.Second

// sendFollow tells the agent, and returns when to tell it again.
func (g *Gateway) sendFollow(ctx context.Context, sess *session) time.Duration {
	g.mu.Lock()
	f := g.follow
	g.mu.Unlock()
	if f == nil {
		return followSoon
	}
	msg := f(ctx)
	if msg == nil {
		return followSoon
	}
	select {
	case sess.send <- &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_FollowAddress{FollowAddress: msg}}:
	case <-ctx.Done():
	}
	return followRefresh
}

// SetEndpoints sets the gateway addresses agents are told to use, in order.
func (g *Gateway) SetEndpoints(f func(store.Node) []*agentv1.GatewayEndpoint) { g.endpoints = f }

// Conn describes a newly connected agent.
type Conn struct {
	Node   store.Node
	Hello  *agentv1.Hello
	Remote string // IP address the agent connected from
}

// AddHooks registers h. It must be called before Serve.
func (g *Gateway) AddHooks(h Hooks) { g.hooks = append(g.hooks, h) }

// Send queues a command for a connected node.
func (g *Gateway) Send(nodeID string, msg *agentv1.ConnectResponse) error {
	g.mu.Lock()
	sess := g.sessions[nodeID]
	g.mu.Unlock()
	if sess == nil {
		return ErrNotConnected
	}
	select {
	case sess.send <- msg:
		return nil
	case <-time.After(5 * time.Second):
		return fmt.Errorf("node %s: command queue full", nodeID)
	}
}

// Serve listens on addr with mTLS until ctx ends. hosts are the names and IPs
// agents use to reach the gateway (put in the server certificate). With
// proxyAddr set, it also listens there for connections Traefik passes on
// with a PROXY protocol header (agent.<domain>:443).
func (g *Gateway) Serve(ctx context.Context, ca *pki.CA, addr, proxyAddr string, hosts []string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	lns := []net.Listener{ln}
	if proxyAddr != "" {
		pln, err := net.Listen("tcp", proxyAddr)
		if err != nil {
			ln.Close()
			return err
		}
		lns = append(lns, ProxyListener(pln))
	}
	return g.ServeListener(ctx, ca, hosts, lns...)
}

// ServeListener is Serve on existing listeners.
func (g *Gateway) ServeListener(ctx context.Context, ca *pki.CA, hosts []string, lns ...net.Listener) error {
	g.ca = ca
	cert, err := ca.ServerCert(append(hosts, pki.GatewayName), 365*24*time.Hour)
	if err != nil {
		return fmt.Errorf("gateway certificate: %w", err)
	}
	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientCAs:    ca.Pool(),
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS13,
	}
	srv := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(tlsCfg)),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: 30 * time.Second, Timeout: 10 * time.Second}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second, PermitWithoutStream: true}),
	)
	agentv1.RegisterAgentGatewayServiceServer(srv, g)
	for _, add := range g.services {
		add(srv)
	}
	go func() {
		<-ctx.Done()
		srv.GracefulStop()
	}()
	errc := make(chan error, len(lns))
	for _, ln := range lns {
		g.log.Info("agent gateway listening", "addr", ln.Addr().String())
		go func() { errc <- srv.Serve(ln) }()
	}
	return <-errc
}

// Leader answers an agent looking for the controller that leads.
func (g *Gateway) Leader(context.Context, *agentv1.LeaderRequest) (*agentv1.LeaderResponse, error) {
	epoch, leading := g.election()
	return &agentv1.LeaderResponse{Leading: leading, Epoch: epoch}, nil
}

func (g *Gateway) Connect(stream grpc.BidiStreamingServer[agentv1.ConnectRequest, agentv1.ConnectResponse]) error {
	ctx := stream.Context()
	node, err := g.Authenticate(ctx)
	if err != nil {
		return err
	}
	if err := g.admit(node); err != nil {
		return err
	}

	first, err := stream.Recv()
	if err != nil {
		return err
	}
	hello := first.GetHello()
	if hello == nil {
		return status.Error(codes.InvalidArgument, "first message must be Hello")
	}
	epoch, leads := g.election()
	if !leads {
		// The agent has other controllers to try.
		return stream.Send(&agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_Welcome{Welcome: &agentv1.Welcome{
			NodeId: node.ID, NotLeader: true,
		}}})
	}
	g.registry.Connected(ctx, node.ID, infoFrom(hello))
	defer g.registry.Disconnected(context.WithoutCancel(ctx), node.ID)
	g.log.Info("agent connected", "node", node.Name, "version", hello.GetAgentVersion())

	if err := stream.Send(&agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_Welcome{Welcome: &agentv1.Welcome{
		NodeId: node.ID, HeartbeatIntervalSeconds: int32(nodes.HeartbeatInterval / time.Second), Gateways: g.endpointsFor(node),
		Epoch: epoch,
	}}}); err != nil {
		return err
	}

	// One writer per stream: Send() from other goroutines goes through the queue.
	sess := newSession(node)
	g.mu.Lock()
	g.sessions[node.ID] = sess // a reconnect replaces the old session
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		if g.sessions[node.ID] == sess {
			delete(g.sessions, node.ID)
		}
		g.mu.Unlock()
	}()
	writeErr := make(chan error, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-sess.send:
				if err := stream.Send(msg); err != nil {
					writeErr <- err
					return
				}
			}
		}
	}()

	remote := ""
	if p, ok := peer.FromContext(ctx); ok {
		if host, _, err := net.SplitHostPort(p.Addr.String()); err == nil {
			remote = host
		}
	}
	for _, h := range g.hooks {
		if h.OnConnect != nil {
			h.OnConnect(Conn{Node: node, Hello: hello, Remote: remote})
		}
	}
	defer func() {
		for _, h := range g.hooks {
			if h.OnDisconnect != nil {
				h.OnDisconnect(node)
			}
		}
	}()

	go func() {
		for {
			wait := g.sendFollow(ctx, sess)
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}()

	recv := make(chan *agentv1.ConnectRequest)
	recvErr := make(chan error, 1)
	go func() {
		for {
			msg, err := stream.Recv()
			if err != nil {
				recvErr <- err
				return
			}
			select {
			case recv <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case <-sess.drop:
			g.log.Info("agent disconnected", "node", node.Name, "reason", "no longer taken")
			return status.Error(codes.Unavailable, "this controller no longer takes this server")
		case err := <-writeErr:
			g.log.Info("agent disconnected", "node", node.Name, "err", err)
			return nil
		case err := <-recvErr:
			if !errors.Is(err, context.Canceled) && status.Code(err) != codes.Canceled {
				g.log.Info("agent disconnected", "node", node.Name, "err", err)
			}
			return nil
		case msg := <-recv:
			switch m := msg.Msg.(type) {
			case *agentv1.ConnectRequest_Heartbeat:
				g.registry.Heartbeat(ctx, node.ID, metricsFrom(m.Heartbeat.GetMetrics()))
				for _, h := range g.hooks {
					if h.OnHeartbeat != nil {
						h.OnHeartbeat(node, m.Heartbeat)
					}
				}
			case *agentv1.ConnectRequest_TaskStatus:
				for _, h := range g.hooks {
					if h.OnTaskStatus != nil {
						h.OnTaskStatus(node, m.TaskStatus)
					}
				}
			case *agentv1.ConnectRequest_TaskEvent:
				for _, h := range g.hooks {
					if h.OnTaskEvent != nil {
						h.OnTaskEvent(node, m.TaskEvent)
					}
				}
			case *agentv1.ConnectRequest_Logs:
				for _, h := range g.hooks {
					if h.OnLogs != nil {
						h.OnLogs(node, m.Logs)
					}
				}
			case *agentv1.ConnectRequest_ExecOutput:
				for _, h := range g.hooks {
					if h.OnExecOutput != nil {
						h.OnExecOutput(node, m.ExecOutput)
					}
				}
			case *agentv1.ConnectRequest_DockerReply:
				for _, h := range g.hooks {
					if h.OnDockerReply != nil {
						h.OnDockerReply(node, m.DockerReply)
					}
				}
			case *agentv1.ConnectRequest_ProbeReply:
				for _, h := range g.hooks {
					if h.OnProbeReply != nil {
						h.OnProbeReply(node, m.ProbeReply)
					}
				}
			case *agentv1.ConnectRequest_RttReport:
				for _, h := range g.hooks {
					if h.OnRttReport != nil {
						h.OnRttReport(node, m.RttReport)
					}
				}
			case *agentv1.ConnectRequest_UpgradeResult:
				for _, h := range g.hooks {
					if h.OnUpgradeResult != nil {
						h.OnUpgradeResult(node, m.UpgradeResult)
					}
				}
			case *agentv1.ConnectRequest_RenewCertificate:
				g.renew(ctx, node, sess, m.RenewCertificate.GetCsr())
			case *agentv1.ConnectRequest_Result:
			case *agentv1.ConnectRequest_Hello:
				return status.Error(codes.InvalidArgument, "Hello sent twice")
			}
		}
	}
}

func (g *Gateway) endpointsFor(n store.Node) []*agentv1.GatewayEndpoint {
	if g.endpoints == nil {
		return nil
	}
	return g.endpoints(n)
}

// Authenticate maps the verified client certificate to a node.
func (g *Gateway) Authenticate(ctx context.Context) (store.Node, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return store.Node{}, status.Error(codes.Unauthenticated, "no peer")
	}
	ti, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(ti.State.VerifiedChains) == 0 || len(ti.State.VerifiedChains[0]) == 0 {
		return store.Node{}, status.Error(codes.Unauthenticated, "client certificate required")
	}
	leaf := ti.State.VerifiedChains[0][0]
	n, err := g.st.NodeByID(ctx, leaf.Subject.CommonName)
	if errors.Is(err, store.ErrNotFound) {
		return n, status.Error(codes.PermissionDenied, "node has been removed")
	} else if err != nil {
		return n, status.Error(codes.Internal, "lookup node")
	}
	cur, prev, err := g.st.NodeCertSerials(ctx, n.ID)
	if err != nil {
		return n, status.Error(codes.Internal, "lookup node certificate")
	}
	switch serial := leaf.SerialNumber.Text(16); {
	case serial == cur:
		if prev != "" { // renewal completed: the old certificate is no longer accepted
			if err := g.st.ConfirmNodeCert(ctx, n.ID); err != nil {
				g.log.Warn("confirm node certificate", "node", n.Name, "err", err)
			}
		}
	case prev != "" && serial == prev:
		// Renewed, but the agent has not switched to the new certificate yet.
	default:
		return n, status.Error(codes.PermissionDenied, "certificate has been replaced")
	}
	return n, nil
}

func infoFrom(h *agentv1.Hello) nodes.Info {
	i := h.GetInfo()
	return nodes.Info{
		Hostname: i.GetHostname(), OS: i.GetOs(), Kernel: i.GetKernel(), Arch: i.GetArch(),
		CPUCores: int(i.GetCpuCores()), MemoryBytes: i.GetMemoryBytes(), DiskBytes: i.GetDiskBytes(),
		DockerVersion: i.GetDockerVersion(), AgentVersion: h.GetAgentVersion(),
		Region: i.GetRegion(), Zone: i.GetZone(), Provider: i.GetProvider(),
		Addresses: i.GetAddresses(),
	}
}

func metricsFrom(m *agentv1.NodeMetrics) nodes.Metrics {
	return nodes.Metrics{
		CPUPercent: m.GetCpuPercent(), MemoryUsedBytes: m.GetMemoryUsedBytes(), MemoryTotalBytes: m.GetMemoryTotalBytes(),
		DiskUsedBytes: m.GetDiskUsedBytes(), DiskTotalBytes: m.GetDiskTotalBytes(),
		Load1: m.GetLoad1(), Load5: m.GetLoad5(), Load15: m.GetLoad15(),
		NetRxBytes: m.GetNetRxBytes(), NetTxBytes: m.GetNetTxBytes(), UptimeSeconds: m.GetUptimeSeconds(),
	}
}

// renew signs a new node certificate (§6.1, 90-day validity).
func (g *Gateway) renew(ctx context.Context, node store.Node, sess *session, csr string) {
	certPEM, serial, err := g.ca.SignNodeCSR([]byte(csr), node.ID)
	if err != nil {
		g.log.Warn("certificate renewal rejected", "node", node.Name, "err", err)
		return
	}
	if err := g.st.RotateNodeCert(ctx, node.ID, serial); err != nil {
		g.log.Error("store renewed certificate", "node", node.Name, "err", err)
		return
	}
	g.log.Info("node certificate renewed", "node", node.Name, "serial", serial)
	select {
	case sess.send <- &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_Certificate{Certificate: &agentv1.CertificateIssued{Certificate: string(certPEM)}}}:
	case <-ctx.Done():
	}
}
