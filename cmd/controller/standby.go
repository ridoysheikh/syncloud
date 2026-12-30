// Standby controllers (Phase 30d): this server either leads, and keeps the
// standbys' copies up to date, or follows until it is elected.

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ridoysheikh/syncloud/internal/agent"
	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/api"
	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/config"
	"github.com/ridoysheikh/syncloud/internal/fanout"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	controlv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/control/v1"
	"github.com/ridoysheikh/syncloud/internal/ha"
	"github.com/ridoysheikh/syncloud/internal/mesh"
	"github.com/ridoysheikh/syncloud/internal/pki"
	"github.com/ridoysheikh/syncloud/internal/replica"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/upgrade"
	"github.com/ridoysheikh/syncloud/internal/version"
)

// How often the leader checks its standbys and the voter list, and how long
// it waits for a changed list to reach them before it restarts with it.
const (
	membershipEvery = 10 * time.Second
	membershipGrace = 15 * time.Second
)

// A copy that has not been in step for this long does not lead by itself: it
// would lose more than the changes of a few minutes.
const freshFor = 5 * time.Minute

// standbys is this server's part when there are standby controllers.
type standbys struct {
	cfg     config.Controller
	log     *slog.Logger
	local   ha.Local
	cluster ha.Cluster // the voters this process started with

	node      *ha.Node
	transport *ha.Transport
	follower  *replica.Follower

	record *copyRecord // what the data directory holds

	source atomic.Pointer[replica.Source]  // set while leading
	copier atomic.Pointer[replica.Service] // likewise
	epoch  atomic.Uint64
	copies atomic.Pointer[copies] // set while leading
	// upgrading: a new release is being fetched.
	upgrading atomic.Bool
}

// rolesOf returns this server's part among the controllers, or nil when it is
// the only one. A controller whose first standby was just added takes its
// part here.
func rolesOf(ctx context.Context, cfg config.Controller) (*ha.Local, error) {
	local, err := ha.ReadLocal(cfg.DataDir)
	if err != nil || local != nil || !fileExists(cfg.DBPath()) {
		return local, err
	}
	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	defer st.Close()
	rows, err := st.ListControllers(ctx)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	self, err := st.NodeByName(ctx, LocalNodeName)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	// The leader is a voter too: after a takeover it follows the others.
	if err := st.SetController(ctx, self.ID, store.ControllerStandby, time.Now()); err != nil {
		return nil, err
	}
	cluster, err := clusterOf(ctx, st, cfg)
	if err != nil {
		return nil, err
	}
	cluster.Leader, cluster.Schema = self.Name, store.LatestSchema()
	// One voter first: the leader serves alone with it, and adds the rest.
	var alone ha.Cluster
	if v, ok := cluster.Voter(self.ID); ok {
		alone.Voters = []ha.Voter{v}
		cluster = ha.Step(alone, cluster)
	}
	local = &ha.Local{Self: self.ID, AgentDir: cfg.AgentDataDir, Leads: true}
	if err := ha.WriteCluster(cfg.DataDir, cluster); err != nil {
		return nil, err
	}
	return local, ha.WriteLocal(cfg.DataDir, *local)
}

// clusterOf lists the voters as the database has them. A node that is not on
// the private network yet is left out until it is.
func clusterOf(ctx context.Context, st *store.Store, cfg config.Controller) (ha.Cluster, error) {
	var out ha.Cluster
	rows, err := st.ListControllers(ctx)
	if err != nil {
		return out, err
	}
	nets, err := st.ListNodeNetworks(ctx)
	if err != nil {
		return out, err
	}
	_, gatewayPort, err := net.SplitHostPort(cfg.AgentListen)
	if err != nil {
		return out, fmt.Errorf("--agent-listen: %w", err)
	}
	for _, row := range rows {
		i := slices.IndexFunc(nets, func(n store.NodeNetwork) bool { return n.NodeID == row.NodeID })
		if i < 0 {
			continue
		}
		ip := mesh.MeshAddr(nets[i].MeshIndex).String()
		out.Voters = append(out.Voters, ha.Voter{
			ID: row.NodeID, Name: nets[i].NodeName, Role: ha.Role(row.Role),
			Addr:    net.JoinHostPort(ip, strconv.Itoa(cfg.HAPort)),
			Gateway: net.JoinHostPort(ip, gatewayPort),
		})
	}
	slices.SortFunc(out.Voters, func(a, b ha.Voter) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// runRoles follows the leader until this server is elected, then leads.
func runRoles(ctx context.Context, stop context.CancelFunc, cfg config.Controller, log *slog.Logger, local ha.Local, reload func() (config.Controller, error)) error {
	id, err := agent.ReadIdentity(local.AgentDir)
	if err != nil {
		return fmt.Errorf("standby controllers need this server's agent (--agent-data-dir): %w", err)
	}
	h := &standbys{cfg: cfg, log: log, local: local, record: openCopyRecord(cfg.DataDir)}
	h.follower, err = replica.NewFollower(&tls.Config{
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return id.Certificate() },
		RootCAs:              id.Roots(), ServerName: pki.GatewayName, MinVersion: tls.VersionTLS13,
	}, cfg.DataDir, log)
	if err != nil {
		return err
	}

	h.follower.Version = version.Version
	h.follower.OnCopy = func() { h.record.note(ha.Copy{Partial: true}) }
	h.follower.OnApplied = func(at replica.Position) {
		var epoch uint64
		if c, err := ha.ReadCluster(cfg.DataDir); err == nil && c != nil {
			epoch = c.Epoch // the leader sends its voter list before its data
		}
		h.record.note(ha.Copy{Epoch: epoch, Position: ha.Position{Generation: at.Generation, Offset: at.Offset}, Synced: time.Now()})
	}
	h.follower.OnUpgrade = func(release string) { h.selfUpgrade(ctx, release) }
	cluster, err := h.join(ctx, id.Gateways)
	if err != nil || ctx.Err() != nil {
		return err
	}
	h.cluster = cluster
	self, _ := cluster.Voter(local.Self)
	h.transport, err = ha.Listen(ha.TransportConfig{
		ID: local.Self, Listen: self.Addr, Peers: cluster.Peers(), Membership: cluster.Membership(),
		Roots: id.Roots(), Cert: id.Certificate, Status: h.status, Log: log,
		HTTP: fanout.Receiver(cfg.VictoriaMetricsURL, cfg.VictoriaLogsURL),
	})
	if err != nil {
		// The private network may not be up yet: started again shortly.
		return fmt.Errorf("listen for the other controllers: %w", err)
	}
	defer h.transport.Close()
	start := func() (*ha.Node, error) {
		return ha.Start(ctx, ha.Config{
			ID: local.Self, Peers: cluster.Peers(), Dir: cluster.Dir(cfg.DataDir),
			Bootstrap: h.local.Leads, Takeover: h.local.Takeover, Status: h.status,
			Transport: h.transport.Raft(), Query: h.transport.Query, Log: log,
		})
	}
	// A vote among three or more proves who leads; with two, only following
	// first, or a person's take-over, does.
	wasLeading := h.local.Leads && !h.local.Takeover
	if h.node, err = start(); err != nil {
		return fmt.Errorf("controller election: %w", err)
	}
	if h.node.Replaced() {
		wasLeading = false
		log.Warn("another controller took over: this one is now a standby")
		h.node.Stop()
		h.local.Leads = false
		if err := ha.WriteLocal(cfg.DataDir, h.local); err != nil {
			return err
		}
		if h.node, err = start(); err != nil {
			return fmt.Errorf("controller election: %w", err)
		}
	}
	defer h.node.Stop()

	followCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	changed := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.follow(followCtx, id.Gateways)
	}()
	go h.watch(followCtx, changed)
	log.Info("standby controller: waiting to be elected", "leader", cluster.Leader)
	stopServing := sync.OnceFunc(h.serveStandby())
	defer stopServing()

	select {
	case epoch := <-h.node.Lead():
		cancel()
		<-done
		stopServing() // the leader's API listens there
		if h.tooOld() {
			return errors.New("the data was migrated by a newer release than this one: upgrade this controller first (install.sh --standby --version of the newer one)")
		}
		h.local.Leads, h.local.Takeover = true, false
		if err := ha.WriteLocal(cfg.DataDir, h.local); err != nil {
			return err
		}
		h.epoch.Store(epoch)
		h.cluster.Epoch, h.cluster.Leader = epoch, self.Name
		h.cluster.Schema = store.LatestSchema()
		if err := ha.WriteCluster(cfg.DataDir, h.cluster); err != nil {
			return err
		}
		if len(cluster.Voters) >= 3 || !wasLeading {
			// Takes the recovery storage over in the background.
			if err := backup.WriteElected(cfg.DataDir); err != nil {
				return err
			}
		}
		log.Info("this controller leads", "epoch", epoch)
		return lead(ctx, stop, takeOverSettings(cfg, log, reload), log, h)
	case <-changed:
		log.Info("the controllers changed: restarting")
		return nil
	case <-ctx.Done():
		return nil
	}
}

// join returns the voter list, fetching it from the leader first on a new
// standby, which only knows where its agent connects.
func (h *standbys) join(ctx context.Context, gateways []string) (ha.Cluster, error) {
	for {
		c, err := ha.ReadCluster(h.cfg.DataDir)
		if err != nil {
			return ha.Cluster{}, err
		}
		if c != nil {
			if _, ok := c.Voter(h.local.Self); ok {
				return *c, nil
			}
		}
		attempt, cancel := context.WithCancel(ctx)
		go func() {
			for {
				select {
				case <-attempt.Done():
					return
				case <-time.After(time.Second):
				}
				if c, err := ha.ReadCluster(h.cfg.DataDir); err == nil && c != nil {
					if _, ok := c.Voter(h.local.Self); ok {
						cancel()
						return
					}
				}
			}
		}()
		for _, addr := range gateways {
			if err := h.follower.Follow(attempt, addr); err != nil && attempt.Err() == nil {
				h.log.Info("standby controller: cannot follow the leader yet", "at", addr, "err", err)
			}
		}
		cancel()
		select {
		case <-ctx.Done():
			return ha.Cluster{}, nil
		case <-time.After(3 * time.Second):
		}
	}
}

// follow keeps the copy up to date from whoever leads.
func (h *standbys) follow(ctx context.Context, gateways []string) {
	for ctx.Err() == nil {
		var addrs []string
		if id, _, ok := h.node.Leader(); ok {
			if v, ok := h.cluster.Voter(id); ok {
				addrs = []string{v.Gateway}
			}
		}
		if addrs == nil {
			// Two controllers don't elect: ask each.
			for _, v := range h.cluster.Voters {
				if v.ID != h.local.Self && v.Role == ha.Standby {
					addrs = append(addrs, v.Gateway)
				}
			}
			addrs = append(addrs, gateways...)
		}
		for _, addr := range addrs {
			if err := h.follower.Follow(ctx, addr); err != nil && ctx.Err() == nil {
				h.log.Debug("standby controller: not following", "at", addr, "err", err)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// watch notices a changed voter list, and records that this server follows,
// which keeps commands off its copy.
func (h *standbys) watch(ctx context.Context, changed chan<- struct{}) {
	local := h.local
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
		if _, ok := h.follower.Position(); !ok {
			continue
		}
		upgrade.ConfirmStandby(h.cfg.DataDir, version.Version)
		// Following again ends an order to take over that was not used.
		if local.Leads || local.Takeover {
			local.Leads, local.Takeover = false, false
			if err := ha.WriteLocal(h.cfg.DataDir, local); err != nil {
				h.log.Warn("standby controller: record the role", "err", err)
			}
		}
		c, err := ha.ReadCluster(h.cfg.DataDir)
		if err == nil && c != nil && c.Membership() != h.cluster.Membership() {
			close(changed)
			return
		}
	}
}

// status is what the other voters are told.
func (h *standbys) status() ha.Status {
	if src := h.source.Load(); src != nil {
		p := src.End()
		return ha.Status{Epoch: h.epoch.Load(), Position: ha.Position{Generation: p.Generation, Offset: p.Offset}, Complete: true, Leading: true}
	}
	var listed uint64
	if c, err := ha.ReadCluster(h.cfg.DataDir); err == nil && c != nil {
		listed = c.Epoch
	}
	whole := fileExists(h.cfg.DBPath()) && !h.tooOld()
	rec := h.record.get()
	switch {
	case rec == nil:
		// Nothing received yet: only a controller that leads has the data.
		return ha.Status{Epoch: listed, Complete: h.local.Leads && whole}
	case rec.Led:
		return ha.Status{Epoch: rec.Epoch, Position: rec.Position, Complete: whole}
	}
	return ha.Status{Epoch: rec.Epoch, Position: rec.Position, Complete: whole && !rec.Partial,
		Stale: time.Since(rec.Synced) > freshFor}
}

// place is the node this controller leads on and its private address.
func (h *standbys) place() (node string, addr netip.Addr) {
	v, _ := h.cluster.Voter(h.local.Self)
	if ap, err := netip.ParseAddrPort(v.Addr); err == nil {
		addr = ap.Addr()
	}
	return v.Name, addr
}

// servers are the nodes that run a controller.
// endpoints are the other control servers as agents reach them.
func (h *standbys) endpoints(ctx context.Context, st *store.Store, leader string) []api.GatewayEndpoint {
	c, err := ha.ReadCluster(h.cfg.DataDir)
	if err != nil || c == nil {
		c = &h.cluster
	}
	nets, err := st.ListNodeNetworks(ctx)
	if err != nil {
		h.log.Warn("list the control servers' addresses", "err", err)
	}
	return controlEndpoints(c.Voters, leader, nets)
}

// controlEndpoints are where the next leader could be: every other standby,
// on the private network (it outlives the leader) and on its public address.
// Both are checked by the name every gateway certificate carries, so they
// work whichever server's certificate answers.
func controlEndpoints(voters []ha.Voter, leader string, nets []store.NodeNetwork) []api.GatewayEndpoint {
	var out []api.GatewayEndpoint
	for _, v := range voters {
		if v.Role != ha.Standby || v.Name == leader {
			continue
		}
		out = append(out, api.GatewayEndpoint{Address: v.Gateway, ServerName: pki.GatewayName})
		_, port, err := net.SplitHostPort(v.Gateway)
		if err != nil {
			continue
		}
		for _, n := range nets {
			if host, _, err := net.SplitHostPort(n.Endpoint); err == nil && n.NodeName == v.Name {
				out = append(out, api.GatewayEndpoint{Address: net.JoinHostPort(host, port), ServerName: pki.GatewayName})
			}
		}
	}
	return out
}

func (h *standbys) counts(leader string) (standbys, voters int) {
	for _, v := range h.cluster.Voters {
		if v.Role == ha.Standby && v.Name != leader {
			standbys++
		}
	}
	return standbys, len(h.cluster.Voters)
}

func (h *standbys) servers() []string {
	c, err := ha.ReadCluster(h.cfg.DataDir)
	if err != nil || c == nil {
		c = &h.cluster
	}
	var out []string
	for _, v := range c.Voters {
		if v.Role == ha.Standby {
			out = append(out, v.Name)
		}
	}
	return out
}

// alone reports that no standby holds what this controller has: none is
// connected with a copy, or the one that is cannot keep up.
func (h *standbys) alone() bool {
	svc := h.copier.Load()
	if svc == nil || svc.Copies() == 0 {
		return true
	}
	_, behind := svc.Behind()
	return behind
}

// serve starts what a leader does for its standbys. source is closed by the
// caller after the store.
func (h *standbys) serve(ctx context.Context, stop context.CancelFunc, st *store.Store, source *replica.Source, gw *agentgw.Gateway) {
	h.source.Store(source)
	go h.recordOwn(ctx, source)
	svc := &replica.Service{
		Source: source, Log: h.log, Temp: h.cfg.DataDir, Version: version.Version,
		Files: func() (map[string]string, error) {
			return backup.StateFiles(h.cfg.DataDir, map[string]string{"host/controller.env": settingsToShare(h.cfg.DataDir, controllerEnvFile)})
		},
		Allow: func(ctx context.Context) (string, error) {
			n, err := gw.Authenticate(ctx)
			if err != nil {
				return "", err
			}
			role, err := st.ControllerRole(ctx, n.ID)
			if err != nil {
				return "", status.Error(codes.Internal, "lookup controller")
			}
			if role != store.ControllerStandby {
				return "", status.Error(codes.PermissionDenied, "not a standby controller")
			}
			return n.Name, nil
		},
	}
	// Kept in the database: a restored or moved cluster must go on from it.
	if err := st.SetEpoch(ctx, h.epoch.Load()); err != nil {
		h.log.Error("record the leader's epoch", "err", err)
	}
	h.copier.Store(svc)
	gw.Register(func(s grpc.ServiceRegistrar) { controlv1.RegisterControlServiceServer(s, svc) })
	gw.SetLeadership(func() (uint64, bool) { return h.epoch.Load(), true })
	go svc.Run(ctx)
	go h.keepMembership(ctx, stop, st, gw)
	go func() {
		select {
		case <-ctx.Done():
		case <-h.node.Lost():
			// Another may lead within seconds: nothing may go on here.
			h.log.Error("this controller lost its leadership: stopping at once")
			os.Exit(1)
		}
	}()
}

// confirm holds an answer until a standby has the change.
func (h *standbys) confirm(ctx context.Context) {
	if svc := h.copier.Load(); svc != nil {
		svc.Confirm(ctx)
	}
}

// standbyProblem is what is wrong with the standbys' copies ("": nothing).
func (h *standbys) standbyProblem(ctx context.Context, st *store.Store, leader string) string {
	svc := h.copier.Load()
	if svc == nil {
		return ""
	}
	if since, behind := svc.Behind(); behind {
		return "the standby has been too slow since " + since.UTC().Format("15:04 UTC") +
			": changes are reported as done before it has them, so the last ones would be lost with this server"
	}
	c, err := ha.ReadCluster(h.cfg.DataDir)
	if err != nil || c == nil {
		return ""
	}
	others := slices.ContainsFunc(c.Voters, func(v ha.Voter) bool { return v.Role == ha.Standby && v.Name != leader })
	if others && svc.Copies() == 0 {
		return "no standby is connected and holding a copy: losing this server would lose what changed since one last did"
	}
	return ""
}

// keepMembership publishes the voter list, restarts when the voters change,
// and notices a takeover when there are too few voters to elect.
func (h *standbys) keepMembership(ctx context.Context, stop context.CancelFunc, st *store.Store, gw *agentgw.Gateway) {
	// Witnesses ever listed: one that was removed is told too, so that it
	// gives up its vote.
	witnesses := map[string]bool{}
	for _, v := range h.cluster.Voters {
		witnesses[v.ID] = v.Role == ha.Witness
	}
	// The list being passed round: since when, and who was sent it.
	var pending string
	var since, warned time.Time
	sent := map[string]bool{}
	for {
		c, err := clusterOf(ctx, st, h.cfg)
		if err == nil {
			c.Epoch, c.Leader, c.Schema = h.epoch.Load(), h.cluster.Leader, store.LatestSchema()
			if c.Membership() != h.cluster.Membership() {
				c = ha.Step(h.cluster, c)
				if m := c.Membership(); m != pending {
					pending, since = m, time.Now()
					clear(sent)
				}
			}
			var old *ha.Cluster
			if old, err = ha.ReadCluster(h.cfg.DataDir); err == nil && (old == nil || !reflect.DeepEqual(*old, c)) {
				err = ha.WriteCluster(h.cfg.DataDir, c)
			}
		}
		if err == nil {
			// Witnesses have no copy of the database: they are told.
			list := &agentv1.Voters{}
			for _, v := range c.Voters {
				list.Voters = append(list.Voters, &agentv1.Voters_Voter{Id: v.ID, Addr: v.Addr, Role: string(v.Role)})
			}
			for _, v := range c.Voters {
				if v.Role == ha.Witness {
					witnesses[v.ID] = true
				}
			}
			for id, was := range witnesses {
				if was {
					// Sent again next round, whether it arrived or not.
					if gw.Send(id, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_Voters{Voters: list}}) == nil {
						sent[id] = true
					}
				}
			}
		}
		switch {
		case err != nil:
			if ctx.Err() == nil {
				h.log.Warn("standby controllers: voter list", "err", err)
			}
		case c.Membership() != h.cluster.Membership():
			if time.Since(since) >= membershipGrace && h.listHeld(c, sent) {
				h.log.Info("the controllers changed: restarting")
				stop()
				return
			}
			if time.Since(since) > time.Minute && time.Since(warned) > 5*time.Minute {
				warned = time.Now()
				h.log.Warn("standby controllers: the new voter list waits until enough of them have it: check that they are connected")
			}
		case len(c.Voters) < 3 && h.replaced(ctx, c):
			h.local.Leads = false
			if err := ha.WriteLocal(h.cfg.DataDir, h.local); err != nil {
				h.log.Error("record the role", "err", err)
			}
			h.log.Error("another controller took over: stopping at once")
			os.Exit(1)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(membershipEvery):
		}
	}
}

// replaced reports whether another controller leads with a newer epoch.
func (h *standbys) replaced(ctx context.Context, c ha.Cluster) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, p := range c.Peers() {
		if p.ID == h.local.Self {
			continue
		}
		if st, err := h.transport.Query(ctx, p); err == nil && st.Leading && st.Epoch > h.epoch.Load() {
			return true
		}
	}
	return false
}

// recordOwn keeps saying, while this controller leads, that the data here is
// its own, so that it still knows after a restart.
func (h *standbys) recordOwn(ctx context.Context, source *replica.Source) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		at := source.End()
		h.record.note(ha.Copy{Epoch: h.epoch.Load(), Position: ha.Position{Generation: at.Generation, Offset: at.Offset}, Synced: time.Now(), Led: true})
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// listHeld reports whether enough voters have the list c to restart on it. A
// witness has no way to answer: sending it on a live connection counts.
func (h *standbys) listHeld(c ha.Cluster, sent map[string]bool) bool {
	data, err := os.ReadFile(filepath.Join(h.cfg.DataDir, ha.ClusterFile))
	svc := h.copier.Load()
	if err != nil || svc == nil {
		return false
	}
	return ha.Ready(h.cluster, c, func(v ha.Voter) bool {
		if v.Role == ha.Witness {
			return sent[v.ID]
		}
		return svc.Holds(v.Name, ha.ClusterFile, data)
	})
}
