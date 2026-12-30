// Package agent is syncloud-agent: it joins a node to the controller and keeps
// one outbound mTLS gRPC stream open for heartbeats and (later) commands (§6).
package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc"
	backoffpkg "google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	"github.com/ridoysheikh/syncloud/internal/agent/docker"
	"github.com/ridoysheikh/syncloud/internal/agent/edgecache"
	"github.com/ridoysheikh/syncloud/internal/agent/netcfg"
	"github.com/ridoysheikh/syncloud/internal/agent/probe"
	"github.com/ridoysheikh/syncloud/internal/agent/sysinfo"
	"github.com/ridoysheikh/syncloud/internal/client"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/pki"
	"github.com/ridoysheikh/syncloud/internal/upgrade"
	"github.com/ridoysheikh/syncloud/internal/version"
)

// State files under the agent's data directory.
const (
	keyFile   = "node.key"
	certFile  = "node.crt"
	caFile    = "ca.crt"
	stateFile = "agent.json"
)

type State struct {
	NodeID     string `json:"nodeId"`
	Name       string `json:"name"`
	Controller string `json:"controller"`
	Gateway    string `json:"gateway"` // the address joined with, tried last
	// Gateways are the controller's addresses for the gateway, in order
	// (Traefik first); sent on join and on every connect.
	Gateways []Endpoint `json:"gateways,omitempty"`
	// Follow finds the controller again if it moves (a recovery).
	Follow *Follow `json:"follow,omitempty"`
	// Epoch is that of the newest leading controller seen. An older one is
	// refused, so that a controller that was replaced commands nothing.
	Epoch uint64 `json:"epoch,omitempty"`
}

// Join registers this machine with the controller using a join token. The
// node key is generated here and never leaves the machine.
// pin, when set, is the controller certificate's public-key pin
// (pki.SPKIPin): its certificate is self-signed on private networks.
func Join(ctx context.Context, dataDir, controllerURL, token, name, pin string) (State, error) {
	if _, err := os.Stat(filepath.Join(dataDir, stateFile)); err == nil {
		return State{}, fmt.Errorf("this machine has already joined (state in %s); remove it to join again", dataDir)
	}
	keyPEM, csrPEM, err := pki.NewNodeKey(name)
	if err != nil {
		return State{}, err
	}
	c, err := client.New(controllerURL, client.Credentials{})
	if err != nil {
		return State{}, err
	}
	if pin != "" {
		c.WithTLS(pki.PinnedTLS(pin))
	}
	resp, err := c.JoinNode(ctx, client.JoinRequest{Token: token, Name: name, CSR: string(csrPEM)})
	if err != nil {
		return State{}, fmt.Errorf("join: %w", err)
	}
	st := State{NodeID: resp.NodeID, Name: resp.Name, Controller: controllerURL, Gateway: resp.GatewayAddress}
	for _, g := range resp.Gateways {
		st.Gateways = append(st.Gateways, Endpoint{Address: g.Address, ServerName: g.ServerName})
	}
	stateJSON, _ := json.MarshalIndent(st, "", "  ")

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return st, err
	}
	for _, f := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{keyFile, keyPEM, 0o600},
		{certFile, []byte(resp.Certificate), 0o644},
		{caFile, []byte(resp.CACertificate), 0o644},
		{stateFile, append(stateJSON, '\n'), 0o644}, // last: its presence means "joined"
	} {
		if err := os.WriteFile(filepath.Join(dataDir, f.name), f.data, f.mode); err != nil {
			return st, err
		}
	}
	return st, nil
}

func loadState(dataDir string) (State, *tls.Config, *certHolder, error) {
	var st State
	b, err := os.ReadFile(filepath.Join(dataDir, stateFile))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil, nil, fmt.Errorf("not joined yet: run `syncloud-agent join` first")
	} else if err != nil {
		return st, nil, nil, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, nil, nil, err
	}
	cert, err := loadNodeCert(dataDir)
	if err != nil {
		return st, nil, nil, err
	}
	holder := &certHolder{}
	holder.set(cert)
	caPEM, err := os.ReadFile(filepath.Join(dataDir, caFile))
	if err != nil {
		return st, nil, nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return st, nil, nil, errors.New("invalid CA certificate")
	}
	if len(st.endpoints()) == 0 {
		return st, nil, nil, errors.New("no gateway address: run `syncloud-agent set-controller`")
	}
	// ServerName is set per gateway address (endpointTLS).
	return st, &tls.Config{
		// Read on every handshake, so a renewed certificate is used on the next reconnect.
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return holder.get(), nil },
		RootCAs:              pool, // only the cluster CA is trusted for the gateway
		MinVersion:           tls.VersionTLS13,
	}, holder, nil
}

// Options tune the agent.
type Options struct {
	// Network joins the WireGuard mesh (§8). It needs root.
	Network bool
	// AdvertiseAddress is the address peers dial for WireGuard ("" = the
	// address the controller sees).
	AdvertiseAddress string
	// RenewBefore renews the node certificate when less than this is left
	// (default 30 days of the 90-day validity).
	RenewBefore time.Duration
	// NoHostShell refuses node shells (a terminal on the node itself).
	NoHostShell bool
}

// Run keeps the agent connected until ctx ends, reconnecting with backoff.
func Run(ctx context.Context, dataDir string, log *slog.Logger, opts Options) error {
	return RunWith(ctx, dataDir, docker.New(docker.DefaultSocket), log, opts)
}

// RunWith is Run with an explicit Docker client (tests).
func RunWith(ctx context.Context, dataDir string, d *docker.Client, log *slog.Logger, opts Options) error {
	st, tlsCfg, certs, err := loadState(dataDir)
	if err != nil {
		return err
	}
	// One connection per gateway address, made on first use.
	conns := map[Endpoint]*grpc.ClientConn{}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	clientFor := func(e Endpoint) (agentv1.AgentGatewayServiceClient, error) {
		if c := conns[e]; c != nil {
			return agentv1.NewAgentGatewayServiceClient(c), nil
		}
		cfg, err := endpointTLS(tlsCfg, e)
		if err != nil {
			return nil, err
		}
		c, err := grpc.NewClient(e.Address,
			grpc.WithTransportCredentials(credentials.NewTLS(cfg)),
			// A dead server is noticed within seventeen seconds.
			grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 12 * time.Second, Timeout: 5 * time.Second, PermitWithoutStream: true}),
			// A blocked address fails sooner, so the next one is tried.
			grpc.WithConnectParams(grpc.ConnectParams{Backoff: backoffConfig(), MinConnectTimeout: 10 * time.Second}),
		)
		if err != nil {
			return nil, err
		}
		conns[e] = c
		return agentv1.NewAgentGatewayServiceClient(c), nil
	}
	info := sysinfo.StaticInfo(ctx, "/")

	vote := newWitness(dataDir, log)
	vote.load(ctx)
	defer vote.close()

	runner := NewRunner(d, log)
	go runner.Watch(ctx)
	net, err := netcfg.New(dataDir, d, log, opts.Network)
	if err != nil {
		return fmt.Errorf("network: %w", err)
	}
	go net.Run(ctx)
	runner.NetworkReady = net.Ready
	started := make(chan struct{}, 1)
	runner.OnStart = func() {
		net.Kick()
		select {
		case started <- struct{}{}:
		default:
		}
	}
	logs := NewLogShipper(d, dataDir, log)
	go logs.Run(ctx)
	stats := NewTaskStats(d, log)
	go stats.Run(ctx)
	execs := newExecSessions(d, log)
	execs.hostShell = !opts.NoHostShell
	go collectGarbage(ctx, d, dataDir, log)
	renewBefore := opts.RenewBefore
	if renewBefore == 0 {
		renewBefore = 30 * 24 * time.Hour
	}
	a := &agentLink{info: info, runner: runner, net: net, logs: logs, stats: stats, execs: execs, advertise: opts.AdvertiseAddress, log: log,
		life: ctx, witness: vote, dataDir: dataDir, certs: certs, renewBefore: renewBefore, extra: make(chan *agentv1.ConnectRequest, 8), state: st,
		features: []string{probe.Feature}}
	go a.keepAddresses(ctx, d, started)
	if opts.Network {
		a.features = append(a.features, netcfg.Feature)
		a.edgeCache = &edgecache.Cache{Dir: dataDir, Upstream: net.EdgeUpstream}
		if ln, err := listenLocal(ctx, edgecache.Addr, a.edgeCache); err != nil {
			log.Warn("no local copy of the edge's routes; Traefik asks the controller", "err", err)
		} else {
			defer ln.Close()
			a.features = append(a.features, edgecache.Feature)
		}
	}
	a.upgrade = &selfUpgrade{dataDir: dataDir, log: log, report: a.report}
	if p, ok := upgrade.ReadAgentPending(dataDir); ok && p.Version == version.Version {
		log.Info("upgraded agent starting; confirming once connected", "from", p.From)
	}

	eps := st.endpoints()
	log.Info("agent starting", "node", st.Name, "gateway", eps[0].Address, "version", version.Version)
	idx, round := 0, 0
	failed := -1           // the address whose session was just refused
	var followed time.Time // when the controller's address was last looked up
	for {
		if len(eps) > 1 {
			if i, ok := a.findLeader(ctx, eps, failed, conns, clientFor); ok {
				idx = i
			}
		}
		e := eps[idx]
		gw, err := clientFor(e)
		connected := false
		if err == nil {
			connected, err = a.session(ctx, gw, e)
		}
		if ctx.Err() != nil {
			return nil
		}
		if status.Code(err) == codes.PermissionDenied {
			// The node was removed or its certificate replaced: retrying cannot help.
			return fmt.Errorf("controller rejected this node: %w", err)
		}
		// A dropped session retries the same address; a failed one moves
		// on to the next, waiting longer after each full round.
		delay := 500 * time.Millisecond
		failed = idx
		if connected {
			failed = -1
			round = 0
			delay = backoff(0)
		} else if idx = (idx + 1) % len(eps); idx == 0 {
			delay = backoff(round)
			round++
		}
		if followDue(round, followed, time.Now()) {
			followed = time.Now()
			if a.follow(ctx) {
				round = 0
			}
		}
		if now := a.endpoints(); !slices.Equal(now, eps) {
			eps, idx, failed = now, 0, -1 // the controller sent a new list
		}
		log.Warn("disconnected from controller", "gateway", e.Address, "err", err, "next", eps[idx].Address, "retry_in", delay.Round(100*time.Millisecond))
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
}

// agentLink holds what every stream session needs.
type agentLink struct {
	info        nodes.Info
	runner      *Runner
	net         *netcfg.Manager
	logs        *LogShipper
	stats       *TaskStats
	execs       *execSessions
	advertise   string
	log         *slog.Logger
	dataDir     string
	certs       *certHolder
	renewBefore time.Duration

	edgeCache *edgecache.Cache // nil without networking
	witness   *witness
	life      context.Context // the agent's, beyond one session
	features  []string        // told to the controller in Hello

	mu         sync.Mutex
	pendingKey []byte // key for an in-flight renewal
	state      State  // Gateways is updated from Welcome

	extra   chan *agentv1.ConnectRequest // renewals and upgrade results, sent by the writer
	upgrade *selfUpgrade
}

// session runs one stream. connected reports whether the controller accepted it.
func (a *agentLink) session(ctx context.Context, gw agentv1.AgentGatewayServiceClient, via Endpoint) (connected bool, err error) {
	info, runner, log := a.info, a.runner, a.log
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := gw.Connect(ctx)
	if err != nil {
		return false, err
	}
	hello := &agentv1.Hello{
		AgentVersion: version.Version,
		Info: &agentv1.NodeInfo{
			Hostname: info.Hostname, Os: info.OS, Kernel: info.Kernel, Arch: info.Arch,
			CpuCores: int32(info.CPUCores), MemoryBytes: info.MemoryBytes, DiskBytes: info.DiskBytes,
			DockerVersion:      info.DockerVersion,
			Region:             info.Region,
			Zone:               info.Zone,
			Provider:           info.Provider,
			Addresses:          info.Addresses,
			WireguardPublicKey: a.net.PublicKey(), AdvertiseAddress: a.advertise,
		},
		Tasks:      runner.Snapshot(ctx),
		Features:   a.features,
		GeoVersion: a.net.GeoTableVersion(),
	}
	runner.addVolumes(ctx, hello)
	err = stream.Send(&agentv1.ConnectRequest{Msg: &agentv1.ConnectRequest_Hello{Hello: hello}})
	if errors.Is(err, io.EOF) {
		// The server ended the stream (e.g. rejected this node); Recv returns the real status.
		_, err = stream.Recv()
	}
	if err != nil {
		return false, err
	}
	first, err := stream.Recv()
	if err != nil {
		return false, err
	}
	welcome := first.GetWelcome()
	if welcome == nil {
		return false, errors.New("expected Welcome from controller")
	}
	if welcome.GetNotLeader() {
		return false, errors.New("this controller is a standby")
	}
	if err := a.follows(welcome.GetEpoch()); err != nil {
		return false, err
	}
	log.Info("connected to controller", "node_id", welcome.GetNodeId(), "gateway", via.Address, "traefik", via.ViaTraefik())
	a.setGateways(welcome.GetGateways())
	a.net.SetConnected(true)
	defer a.net.SetConnected(false)

	interval := time.Duration(welcome.GetHeartbeatIntervalSeconds()) * time.Second
	if interval <= 0 {
		interval = nodes.HeartbeatInterval
	}
	errc := make(chan error, 2)
	if r := upgrade.AgentConnected(a.dataDir, version.Version); r != nil {
		log.Warn("agent upgrade was rolled back", "version", r.Version, "err", r.Error)
		a.report(&agentv1.ConnectRequest{Msg: &agentv1.ConnectRequest_UpgradeResult{UpgradeResult: &agentv1.UpgradeResult{Version: r.Version, Error: r.Error}}})
	}
	if req := a.renewalRequest(); req != nil {
		a.report(req)
	}
	go func() { errc <- writer(ctx, stream, interval, runner, a.net, a.logs, a.stats, a.execs.out, a.extra) }()
	go reportRTT(ctx, log, a.report)
	go func() {
		for {
			msg, err := stream.Recv()
			if err != nil {
				errc <- err
				return
			}
			switch m := msg.Msg.(type) {
			case *agentv1.ConnectResponse_RunTask:
				go runner.Run(ctx, m.RunTask.GetSpec())
			case *agentv1.ConnectResponse_StopTask:
				st := m.StopTask
				if st.GetTaskId() == edgecache.TaskID && st.GetRemove() && a.edgeCache != nil {
					// No longer a load balancer: drop its certificates' keys.
					if err := a.edgeCache.Clear(); err != nil {
						log.Warn("remove the edge's saved routes", "err", err)
					}
				}
				go func() {
					runner.Stop(ctx, st.GetTaskId(), time.Duration(st.GetTimeoutSeconds())*time.Second, st.GetRemove())
					runner.RemoveVolumes(ctx, st.GetRemoveVolumes())
				}()
			case *agentv1.ConnectResponse_Network:
				a.net.Submit(m.Network)
			case *agentv1.ConnectResponse_ExecInput:
				a.execs.handle(ctx, m.ExecInput)
			case *agentv1.ConnectResponse_Discovery:
				a.net.SubmitDiscovery(m.Discovery)
			case *agentv1.ConnectResponse_DnsZones:
				a.net.SubmitDNSZones(m.DnsZones)
			case *agentv1.ConnectResponse_MeasuredTimes:
				a.net.SubmitMeasuredTimes(m.MeasuredTimes)
			case *agentv1.ConnectResponse_GeoTable:
				a.net.SubmitGeoTable(m.GeoTable)
			case *agentv1.ConnectResponse_ConfirmNetwork:
				a.net.Confirm(m.ConfirmNetwork.GetGeneration())
			case *agentv1.ConnectResponse_Certificate:
				a.installCertificate(m.Certificate.GetCertificate())
			case *agentv1.ConnectResponse_Voters:
				go a.witness.apply(a.life, clusterFrom(m.Voters))
			case *agentv1.ConnectResponse_PullImage:
				go runner.PrePull(ctx, m.PullImage.GetImage(), m.PullImage.GetRegistryAuth(), m.PullImage.GetRegistryCa())
			case *agentv1.ConnectResponse_UpgradeAgent:
				a.upgrade.chunk(m.UpgradeAgent)
			case *agentv1.ConnectResponse_DockerRequest:
				go a.dockerRequest(ctx, m.DockerRequest)
			case *agentv1.ConnectResponse_ProbeRequest:
				go func(req *agentv1.ProbeRequest) {
					a.report(&agentv1.ConnectRequest{Msg: &agentv1.ConnectRequest_ProbeReply{ProbeReply: probe.Do(ctx, req)}})
				}(m.ProbeRequest)
			case *agentv1.ConnectResponse_FollowAddress:
				a.setFollow(m.FollowAddress)
			}
		}
	}()
	return true, <-errc
}

// report queues a message for the writer without blocking the caller.
func (a *agentLink) report(m *agentv1.ConnectRequest) {
	select {
	case a.extra <- m:
	default:
		a.log.Warn("dropped a message to the controller: queue full")
	}
}

// writer is the only goroutine that sends on the stream (gRPC streams are not
// safe for concurrent sends): heartbeats on a ticker, task statuses as they come.
func writer(ctx context.Context, stream grpc.BidiStreamingClient[agentv1.ConnectRequest, agentv1.ConnectResponse], every time.Duration, runner *Runner, net *netcfg.Manager, logs *LogShipper, stats *TaskStats, execOut <-chan *agentv1.ExecOutput, extra <-chan *agentv1.ConnectRequest) error {
	sampler := sysinfo.NewSampler("/")
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		var msg *agentv1.ConnectRequest
		select {
		case <-ctx.Done():
			return ctx.Err()
		case s := <-runner.out:
			msg = &agentv1.ConnectRequest{Msg: &agentv1.ConnectRequest_TaskStatus{TaskStatus: s}}
		case e := <-runner.events:
			msg = &agentv1.ConnectRequest{Msg: &agentv1.ConnectRequest_TaskEvent{TaskEvent: e}}
		case msg = <-extra:
		case l := <-logs.out:
			msg = logs.batch(l)
		case o := <-execOut:
			msg = &agentv1.ConnectRequest{Msg: &agentv1.ConnectRequest_ExecOutput{ExecOutput: o}}
		case <-t.C:
			m := sampler.Sample()
			msg = &agentv1.ConnectRequest{Msg: &agentv1.ConnectRequest_Heartbeat{Heartbeat: &agentv1.Heartbeat{
				Metrics: &agentv1.NodeMetrics{
					CpuPercent: m.CPUPercent, MemoryUsedBytes: m.MemoryUsedBytes, MemoryTotalBytes: m.MemoryTotalBytes,
					DiskUsedBytes: m.DiskUsedBytes, DiskTotalBytes: m.DiskTotalBytes,
					Load1: m.Load1, Load5: m.Load5, Load15: m.Load15,
					NetRxBytes: m.NetRxBytes, NetTxBytes: m.NetTxBytes, UptimeSeconds: m.UptimeSeconds,
				},
				Network: net.Status(),
				Tasks:   stats.Take(),
			}}}
		}
		if err := stream.Send(msg); err != nil {
			return err
		}
	}
}

// backoff: 1s, 2s, 4s … capped at 30s, with ±25% jitter so nodes don't reconnect in lockstep.
// endpoints are the gateway addresses to try, newest list first.
func (a *agentLink) endpoints() []Endpoint {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state.endpoints()
}

// setGateways stores a new list from the controller (empty: keep the current).
func (a *agentLink) setGateways(list []*agentv1.GatewayEndpoint) {
	eps := endpointsFrom(list)
	if len(eps) == 0 {
		return
	}
	a.mu.Lock()
	same := slices.Equal(a.state.Gateways, eps)
	a.state.Gateways = eps
	a.mu.Unlock()
	if same {
		return
	}
	if err := saveGateways(a.dataDir, eps); err != nil {
		a.log.Warn("save gateway addresses", "err", err)
		return
	}
	a.log.Info("gateway addresses updated", "first", eps[0].Address)
}

func backoffConfig() backoffpkg.Config {
	c := backoffpkg.DefaultConfig
	c.MaxDelay = 30 * time.Second
	return c
}

func backoff(attempt int) time.Duration {
	d := time.Second << min(attempt, 5)
	d = min(d, 30*time.Second)
	return time.Duration(float64(d) * (0.75 + rand.Float64()*0.5))
}

// SetController points a joined agent at a controller that moved (restored
// on a new host): the gateway address and, optionally, the controller URL.
// The node keeps its identity; the restored CA still trusts it.
func SetController(dataDir, gateway, controllerURL string) (State, error) {
	path := filepath.Join(dataDir, stateFile)
	var st State
	b, err := os.ReadFile(path)
	if err != nil {
		return st, fmt.Errorf("not joined: %w", err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, err
	}
	if _, _, err := net.SplitHostPort(gateway); err != nil {
		return st, fmt.Errorf("--gateway must be HOST:PORT: %w", err)
	}
	st.Gateway = gateway
	st.Gateways = nil // the controller sends its new list once connected
	if controllerURL != "" {
		st.Controller = controllerURL
	}
	out, _ := json.MarshalIndent(st, "", "  ")
	return st, os.WriteFile(path, append(out, '\n'), 0o644)
}

// listenLocal serves h on a loopback address until the listener is closed.
func listenLocal(ctx context.Context, addr string, h http.Handler) (net.Listener, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return ln, nil
}
