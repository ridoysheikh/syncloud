// Command syncloud-controller runs the SynCloud control plane.
package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata" // job schedules use IANA timezones even on hosts without tzdata

	"golang.org/x/term"

	"github.com/ridoysheikh/syncloud/internal/acmedns"
	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/alerts"
	"github.com/ridoysheikh/syncloud/internal/api"
	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/autoscale"
	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/branding"
	"github.com/ridoysheikh/syncloud/internal/builds"
	"github.com/ridoysheikh/syncloud/internal/certs"
	"github.com/ridoysheikh/syncloud/internal/cli"
	"github.com/ridoysheikh/syncloud/internal/config"
	"github.com/ridoysheikh/syncloud/internal/ctladdr"
	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/discovery"
	"github.com/ridoysheikh/syncloud/internal/dns"
	"github.com/ridoysheikh/syncloud/internal/domain"
	"github.com/ridoysheikh/syncloud/internal/dr"
	"github.com/ridoysheikh/syncloud/internal/edge"
	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/execrelay"
	"github.com/ridoysheikh/syncloud/internal/fwstats"
	"github.com/ridoysheikh/syncloud/internal/gc"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/gitconn"
	"github.com/ridoysheikh/syncloud/internal/gitremote"
	"github.com/ridoysheikh/syncloud/internal/gitserver"
	"github.com/ridoysheikh/syncloud/internal/health"
	"github.com/ridoysheikh/syncloud/internal/hostfw"
	"github.com/ridoysheikh/syncloud/internal/imageref"
	"github.com/ridoysheikh/syncloud/internal/ingress"
	"github.com/ridoysheikh/syncloud/internal/jobs"
	"github.com/ridoysheikh/syncloud/internal/lbprotect"
	"github.com/ridoysheikh/syncloud/internal/logs"
	"github.com/ridoysheikh/syncloud/internal/mesh"
	"github.com/ridoysheikh/syncloud/internal/metrics"
	"github.com/ridoysheikh/syncloud/internal/move"
	"github.com/ridoysheikh/syncloud/internal/nodedocker"
	"github.com/ridoysheikh/syncloud/internal/nodepool"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/pki"
	"github.com/ridoysheikh/syncloud/internal/ports"
	"github.com/ridoysheikh/syncloud/internal/quota"
	"github.com/ridoysheikh/syncloud/internal/recovery"
	dockerregistry "github.com/ridoysheikh/syncloud/internal/registry"
	"github.com/ridoysheikh/syncloud/internal/regmaint"
	"github.com/ridoysheikh/syncloud/internal/regstorage"
	"github.com/ridoysheikh/syncloud/internal/s3"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/shell"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/sysimage"
	"github.com/ridoysheikh/syncloud/internal/system"
	"github.com/ridoysheikh/syncloud/internal/traefik"
	"github.com/ridoysheikh/syncloud/internal/upgrade"
	"github.com/ridoysheikh/syncloud/internal/upgrade/rollout"
	"github.com/ridoysheikh/syncloud/internal/upstream"
	"github.com/ridoysheikh/syncloud/internal/version"
	"github.com/ridoysheikh/syncloud/internal/web"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "syncloud-controller:", err)
		code := 1
		var c interface{ ExitCode() int }
		if errors.As(err, &c) {
			code = c.ExitCode()
		}
		os.Exit(code)
	}
}

const usage = `Usage: syncloud-controller [serve] [flags]   run the controller (default)
       syncloud-controller doctor [flags]    check every component and print fixes
       syncloud-controller restore [flags]   restore a backup into the data directory
       syncloud-controller recover [flags]   rebuild a lost cluster on this server (used by install.sh --restore)
       syncloud-controller recovery-key rotate|verify|rekey  manage the backup recovery key (host only)
       syncloud-controller take-ownership    let a replaced controller own the recovery storage again
       syncloud-controller upgrade [flags]   upgrade to a new release, rolling back if it is unhealthy
       syncloud-controller uninstall [--purge]  remove SynCloud from this host
       syncloud-controller version`

func run(args []string) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "serve":
			return serve(args[1:])
		case "doctor":
			return doctor(args[1:])
		case "restore":
			return restore(args[1:])
		case "recover":
			return recoverCmd(args[1:])
		case "recovery-key":
			return recoveryKeyCmd(args[1:])
		case "take-ownership":
			return takeOwnership(args[1:])
		case "upgrade":
			return upgradeCmd(args[1:])
		case "upgrade-guard":
			return upgradeGuard(args[1:])
		case "uninstall":
			return uninstallCmd(args[1:])
		case "version":
			fmt.Println(version.Version)
			return nil
		case "help":
			fmt.Println(usage)
			return nil
		}
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
	return serve(args)
}

func serve(args []string) error {
	cfg, err := config.LoadController(args)
	if err != nil {
		return err
	}
	level := slog.LevelInfo
	if cfg.Dev {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	box, recoveryKey, err := secrets.LoadOrCreate(cfg.DataDir)
	if err != nil {
		return err
	}
	if recoveryKey != "" {
		if err := st.SetSetting(ctx, store.SettingRecoverySuffixHash, auth.HashToken(secrets.RecoveryKeySuffix(recoveryKey))); err != nil {
			return err
		}
		// For install.sh to show once; removed when setup completes.
		if err := os.WriteFile(filepath.Join(cfg.DataDir, recoveryKeyFile), []byte(recoveryKey+"\n"), 0o600); err != nil {
			return err
		}
	}
	// The recovery key is never kept on the instance; older releases kept a
	// sealed copy for the dashboard, which is removed (see recovery-key rotate).
	if err := st.DeleteSetting(ctx, store.SettingRecoveryKey); err != nil {
		log.Warn("remove the kept recovery key", "err", err)
	}

	brand := branding.New(st)
	if err := brand.Load(ctx); err != nil {
		return err
	}

	token, err := auth.EnsureSetupToken(ctx, st, time.Now())
	if err != nil {
		return fmt.Errorf("setup token: %w", err)
	}
	if token != "" {
		if err := os.WriteFile(filepath.Join(cfg.DataDir, setupTokenFile), []byte(token+"\n"), 0o600); err != nil {
			return err
		}
	} else {
		_ = os.Remove(filepath.Join(cfg.DataDir, setupTokenFile))
	}

	ca, err := pki.LoadOrCreateCA(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("certificate authority: %w", err)
	}

	bus := events.NewBus()
	registry := nodes.NewRegistry(st, bus, log)
	if err := registry.Load(ctx); err != nil {
		return fmt.Errorf("load nodes: %w", err)
	}
	if err := ensureLocalJoinToken(ctx, st, cfg.DataDir); err != nil {
		return fmt.Errorf("local join token: %w", err)
	}

	gwHost, _, err := net.SplitHostPort(cfg.AgentAdvertise)
	if err != nil {
		return fmt.Errorf("--agent-advertise: %w", err)
	}
	gw := agentgw.New(st, registry, log)

	traefikToken, err := loadOrCreateToken(filepath.Join(cfg.DataDir, "traefik.token"))
	if err != nil {
		return err
	}
	regIssuer, err := dockerregistry.LoadOrCreateIssuer(filepath.Join(cfg.DataDir, "registry"))
	if err != nil {
		return fmt.Errorf("registry token issuer: %w", err)
	}
	_, httpsPort, _ := net.SplitHostPort(cfg.PublicHTTPS)
	_, httpPort, _ := net.SplitHostPort(cfg.PublicHTTP)
	devURL := "http://localhost"
	if httpPort != "" && httpPort != "80" {
		devURL += ":" + httpPort
	}
	domains := domain.NewService(st, httpsPort, devURL, traefik.DevRegistryHost)
	if err := domains.Load(ctx); err != nil {
		return err
	}
	publicIP := cfg.PublicIP
	if cfg.Dev && publicIP == "" {
		// Development and tests: the address this machine is reached at,
		// not the NAT's (sslip.io names, suggestions).
		publicIP = devAddress(cfg)
	}
	detector := domain.NewDetector(publicIP)
	if err := initBaseDomain(ctx, cfg, domains, detector, log); err != nil {
		return err
	}

	acmeHTTP, err := acmeHTTPClient(cfg.ACMECAFile)
	if err != nil {
		return err
	}
	// Nothing is written outside the cluster until the controller knows that
	// it owns it (Phase 29c): a replaced one writes nothing.
	var ownerRef atomic.Pointer[backup.Manager]
	standby := func() (string, bool) {
		if b := ownerRef.Load(); b != nil {
			return b.Standby()
		}
		return "the controller is starting", true
	}
	// A recovery holds everything that acts on data or outside until it has
	// brought it back (Phase 29c).
	gate, err := recovery.NewGate(ctx, st)
	if err != nil {
		return fmt.Errorf("load the recovery state: %w", err)
	}
	// A planned move to a new server stops what writes here, and holds
	// everything that changes the cluster (Phase 29d).
	mover, err := move.New(ctx, st, log)
	if err != nil {
		return fmt.Errorf("load the move to a new server: %w", err)
	}
	hold := func(kind string) bool { return gate.Held(kind) || mover.Held(kind) }
	certMgr := certs.New(st, box, bus, log, certs.Config{
		ACME: cfg.ACME, DirectoryURL: cfg.ACMEDirectory, Email: cfg.ACMEEmail, HTTPClient: acmeHTTP,
	})
	certMgr.Standby = standby
	dnsSvc := dns.NewService(st, box, log)
	dnsSvc.Standby = standby
	dnsSvc.CloudflareBase = cfg.CloudflareAPI
	// SynCloud's own challenge server answers _acme-challenge for domains without a provider.
	acmeDNS := acmedns.New(st, log, cfg.AcmeDNSListen)
	if err := acmeDNS.Load(ctx); err != nil {
		log.Warn("challenge server", "err", err)
	}
	defer acmeDNS.Close()
	dnsSvc.Builtin = acmeDNS
	// Its zone (_acme-challenge.<ip>.sslip.io) follows the public address.
	go followChallengeServerIP(ctx, dnsSvc, detector, log)
	if cfg.DNSResolvers != "" {
		for _, r := range strings.Split(cfg.DNSResolvers, ",") {
			if r = strings.TrimSpace(r); r != "" {
				dnsSvc.Resolvers = append(dnsSvc.Resolvers, r)
			}
		}
	}
	// platformCA is what to trust for a platform host while its certificate
	// is self-signed (private networks): the registry bundle includes the
	// dashboard, where Docker fetches registry tokens.
	platformCA := func(host string) string {
		base := domains.Base()
		if base != "" && host == domain.RegistryHost(base) {
			return certMgr.SelfSignedBundle(host, base)
		}
		return certMgr.SelfSignedPEM(host)
	}
	if err := certMgr.Load(ctx); err != nil {
		return fmt.Errorf("load certificates: %w", err)
	}
	certMgr.SetDNS(dns.CertHost{Service: dnsSvc})
	dnsSvc.OnChange = certMgr.Kick

	controllerURL := "http://" + loopbackURLHost(cfg.Listen)
	traefikExtras := traefik.NewExtras(st, log)
	if err := traefikExtras.Reload(ctx); err != nil {
		return fmt.Errorf("load Traefik settings and middlewares: %w", err)
	}
	gitServer := gitserver.New(st, box, domains.Endpoints, log)
	gitServer.Hold = hold
	gitServer.Frozen = mover.GitFrozen
	gitServer.DumpHeld = func() bool { return gate.BackupHeld(recovery.KindGitServer, recovery.KindGitServer) }
	gitServer.Standby = standby
	gitServer.CADir = filepath.Join(cfg.DataDir, "gitserver-ca")
	gitServer.WorkDir = cfg.DataDir
	gitServer.TrustPEM = func() string {
		// The dashboard (webhook target) while its certificate is self-signed.
		base := domains.Base()
		if base == "" {
			return ""
		}
		return certMgr.SelfSignedBundle(base)
	}
	if err := gitServer.Load(ctx); err != nil {
		return fmt.Errorf("load the built-in Git server settings: %w", err)
	}
	var workloads *workload.Manager // set below; routes need certificates too
	var edgesRef atomic.Pointer[edge.Manager]
	// Which Traefik replicas serve each project (D22): the controller and
	// edge pools, or the project's own load-balancer nodes.
	ingressMgr := ingress.New(st, log)
	ingressMgr.ControllerAddr = func(ctx context.Context) string {
		ip, _ := detector.PublicIP(ctx)
		return ip
	}
	if err := ingressMgr.Load(ctx); err != nil {
		return fmt.Errorf("load project ingress: %w", err)
	}
	workload.ProjectBase = ingressMgr.Base
	isIngress := func(name string) bool { _, ok := ingressMgr.Assigned()[name]; return ok }
	// The database manager is created further down, after loops that already
	// read these lists; until then they leave databases out.
	var dbRef atomic.Pointer[dbs.Manager]
	// serviceEntrypoints are the Traefik entrypoints of public service ports
	// (every interface, in development too: the dashboard is reached over
	// the network at its sslip.io name).
	serviceEntrypoints := func() map[string]string {
		out := map[string]string{}
		if workloads == nil {
			return out
		}
		for _, r := range workloads.PublicRoutes(context.Background()) {
			addr := ":" + fmt.Sprint(r.Port)
			if r.Protocol == "udp" {
				addr += "/udp"
			}
			out[r.Entrypoint()] = addr
		}
		if dbMgr := dbRef.Load(); dbMgr != nil {
			for _, p := range dbMgr.PublicPorts(context.Background()) {
				out[dbs.PortEntrypoint(p.Port)] = ":" + fmt.Sprint(p.Port)
			}
		}
		return out
	}
	// Where the registry keeps images (Phase 19), read before the system
	// tasks start so the registry never starts on the wrong storage.
	s3Mgr := s3.New(st, box)
	regStorage := regstorage.New(st, s3Mgr, log)
	if err := regStorage.Load(ctx); err != nil {
		return err
	}
	s3Mgr.InUse = regStorage.EndpointInUse
	s3Mgr.OnChange = regStorage.EndpointChanged
	sysCfg := func(ep domain.Endpoints) system.Config {
		return system.Config{
			RegistryS3: regStorage.S3(), RegistryCopy: regStorage.CopyTarget(), Drill: gate.Drill(),
			GitServer:       gitServer.Config(),
			TraefikSettings: traefikExtras.Settings(),
			ControllerURL:   controllerURL, HTTPAddr: cfg.PublicHTTP, HTTPSAddr: cfg.PublicHTTPS,
			AdminAddr: cfg.TraefikAdmin, TraefikToken: traefikToken, DatabaseEntrypoints: map[string]string{"valkey": cfg.PublicValkey, "postgres": cfg.PublicPostgres},
			PortEntrypoints: serviceEntrypoints(),
			RegistryRealm:   ep.DashboardURL + "/api/v1/registry/token", RegistryTokenCert: regIssuer.CertPath,
		}
	}
	sysMgr := system.NewManager(gw, bus, log, sysCfg(domains.Endpoints()))
	if cfg.SystemTasks {
		gw.AddHooks(sysMgr.Hooks())
		go sysMgr.Run(ctx)
	}
	ctlPorts := []string{portOf(cfg.PublicHTTP), portOf(cfg.PublicHTTPS), portOf(cfg.AgentListen)}
	if host, _, _ := net.SplitHostPort(cfg.Listen); !isLoopback(host) {
		ctlPorts = append(ctlPorts, portOf(cfg.Listen)) // the API was exposed on purpose
	}
	// SynCloud's own challenge DNS server (UDP and TCP, port 53 by default) is open by default,
	// so a domain's _acme-challenge CNAME works the moment the server is set up.
	var dnsPorts []string
	if p := portOf(cfg.AcmeDNSListen); p != "" {
		dnsPorts = []string{p}
	}
	// Edge nodes open HTTP and HTTPS; node pools say which nodes are edges.
	var edgeCheck atomic.Pointer[func(string) bool]
	isEdge := func(id string) bool {
		if f := edgeCheck.Load(); f != nil {
			return (*f)(id)
		}
		return false
	}
	// Public databases open their engine's port on the controller and edges.
	dbPorts := map[string]string{dbs.EngineValkey: portOf(cfg.PublicValkey), dbs.EnginePostgres: portOf(cfg.PublicPostgres)}
	publicPorts := func() []mesh.PublicPort {
		var out []mesh.PublicPort
		if dbMgr := dbRef.Load(); dbMgr != nil {
			for _, e := range dbMgr.PublicEngines(context.Background()) {
				if p := dbPorts[e]; p != "" {
					out = append(out, mesh.PublicPort{Port: p, Protocol: "tcp", Kind: "database"})
				}
			}
			for _, p := range dbMgr.PublicPorts(context.Background()) {
				out = append(out, mesh.PublicPort{Port: fmt.Sprint(p.Port), Protocol: "tcp", Sources: p.Allow, Kind: "database"})
			}
		}
		if workloads != nil {
			for _, r := range workloads.PublicRoutes(context.Background()) {
				t := ingressMgr.Ports(r.Project)
				out = append(out, mesh.PublicPort{Port: fmt.Sprint(r.Port), Protocol: r.Protocol, Sources: r.Allow, Kind: "service", Ingress: &t})
			}
			// Ports on a node's IP are reached on the node that runs the task.
			for nodeID, ps := range workloads.NodePorts(context.Background()) {
				n, ok := registry.Get(nodeID)
				if !ok {
					continue
				}
				for _, p := range ps {
					out = append(out, mesh.PublicPort{Port: p.Range(), Protocol: p.Protocol, Sources: p.Allow, Kind: "service", Node: n.Name,
						Name: p.Service + " port " + p.PortName + " (server IP)"})
				}
			}
		}
		return out
	}
	// The locked-down host firewall (Phase 24): built-in SSH with its guard,
	// the block list and auto-ban, listening ports.
	hostFW := hostfw.New(st, log)
	if err := hostFW.Load(ctx); err != nil {
		return fmt.Errorf("load the host firewall settings: %w", err)
	}
	// A server where another program listens can't take a task that needs the
	// same port.
	if workloads != nil {
		workloads.Listening = func(node, protocol string, lo, hi int) string {
			held := hostFW.Holders(node)
			for n := lo; n <= hi; n++ {
				if proc := held[protocol+"/"+strconv.Itoa(n)]; proc != "" {
					return proc
				}
			}
			return ""
		}
	}
	hostFW.ProtectedIn = func(p netip.Prefix) bool {
		var addrs []string
		if ip, err := detector.PublicIP(context.Background()); err == nil {
			addrs = append(addrs, ip)
		}
		if nets, err := st.ListNodeNetworks(context.Background()); err == nil {
			for _, n := range nets {
				if h, _, err := net.SplitHostPort(n.Endpoint); err == nil {
					addrs = append(addrs, h)
				}
			}
		}
		for _, a := range addrs {
			if ip, err := netip.ParseAddr(a); err == nil && p.Contains(ip.Unmap()) {
				return true
			}
		}
		return false
	}
	// Projects' traffic protection on their load balancers (Phase 25).
	protect := lbprotect.New(st, box, log)
	if err := protect.Load(ctx); err != nil {
		return fmt.Errorf("load project protection: %w", err)
	}
	protect.Valkey = func(ctx context.Context, id string) (dbs.ValkeyTarget, error) {
		if d := dbRef.Load(); d != nil {
			return d.ValkeyTarget(ctx, id)
		}
		return dbs.ValkeyTarget{}, errors.New("managed databases are starting")
	}
	protect.IngressNodes, protect.Assigned = ingressMgr.Nodes, ingressMgr.Assigned
	hostFW.AutoBan = protect.AutoBan
	meshMgr := mesh.NewManager(st, gw, bus, log, detector.PublicIP, mesh.Options{Firewall: cfg.Firewall, ControllerPorts: ctlPorts, ControllerDNSPorts: dnsPorts, IsEdge: isEdge, IsIngress: isIngress, PublicPorts: publicPorts,
		Host: func(node string, cluster []string) ([]*agentv1.FirewallRule, []*agentv1.FirewallGuard, []*agentv1.FirewallBlock) {
			rules, guards, blocks := hostFW.For(node, cluster)
			return rules, append(guards, protect.Guards(node)...), blocks
		}})
	hostFW.OnChange = func() { meshMgr.Changed(context.Background()) }
	protect.OnChange = hostFW.OnChange
	go protect.Run(ctx)
	gw.AddHooks(agentgw.Hooks{OnHeartbeat: hostFW.OnHeartbeat})
	go hostFW.Run(ctx)
	gw.AddHooks(meshMgr.Hooks())
	go meshMgr.Run(ctx)
	certHosts := func(ep domain.Endpoints) []string {
		if ep.BaseDomain == "" {
			return nil
		}
		hosts := []string{ep.BaseDomain, domain.RegistryHost(ep.BaseDomain)}
		if h := gitServer.Host(); h != "" {
			hosts = append(hosts, h)
		}
		if workloads != nil {
			// With the old generated addresses of projects moving ingress.
			for _, r := range ingressRoutes(workloads.Routes(context.Background(), ep.BaseDomain), ingressMgr, ep.BaseDomain, noChain, nil) {
				hosts = append(hosts, r.Host)
			}
		}
		if dbMgr := dbRef.Load(); dbMgr != nil {
			hosts = append(hosts, dbMgr.PublicHosts(context.Background(), ep.BaseDomain)...)
		}
		if workloads != nil {
			// TLS at the load balancer on a public TCP port: a certificate
			// for the address's host (the project's base).
			for _, r := range workloads.PublicRoutes(context.Background()) {
				if r.TLS == workload.TLSTerminate {
					if h := ingressMgr.Base(r.Project, ep.BaseDomain); h != "" && !slices.Contains(hosts, h) {
						hosts = append(hosts, h)
					}
				}
			}
		}
		return hosts
	}
	workloads = workload.NewManager(st, gw, registry, meshMgr.NetworkReady, bus, log)
	workloads.Hold, workloads.ServiceHeld = hold, gate.ServiceHeld
	workloads.Paused = mover.ServicePaused
	if lo, hi, ok := portRange(cfg.PublicPorts); ok {
		workloads.PublicPortRange = [2]int{lo, hi}
	} else {
		return fmt.Errorf("--public-ports %q: want LOW-HIGH within 1024–65535", cfg.PublicPorts)
	}
	dbLo, dbHi, ok := portRange(cfg.PublicDBPorts)
	if !ok {
		return fmt.Errorf("--public-db-ports %q: want LOW-HIGH within 1024–65535", cfg.PublicDBPorts)
	}
	if r := workloads.PublicPortRange; dbLo <= r[1] && r[0] <= dbHi {
		return fmt.Errorf("--public-db-ports %s overlaps --public-ports %s", cfg.PublicDBPorts, cfg.PublicPorts)
	}
	// The port table (Phase 26): every public port on every node of the
	// load balancer that serves it, so a port is never given out twice on
	// one node. A project's ports open on its own load balancer, the
	// shared one is the controller plus the edge pools.
	var poolsRef atomic.Pointer[nodepool.Manager]
	portTable := ports.New(st, log)
	portTable.Target = ingressMgr.Ports
	portTable.Shared = func() []string {
		out := []string{mesh.ControllerNode}
		if p := poolsRef.Load(); p != nil {
			for _, v := range p.EdgeNodes() {
				out = append(out, v.Name)
			}
		}
		return out
	}
	portTable.Holders = hostFW.Holders
	portTable.Ranges = [][2]int{workloads.PublicPortRange, {dbLo, dbHi}}
	portTable.Sources = []ports.Source{workloads.PortWants}
	workloads.Ports = portTable
	nodeIP := func(nodeID string) string {
		if nn, err := st.NodeNetwork(context.Background(), nodeID); err == nil {
			if host, _, err := net.SplitHostPort(nn.Endpoint); err == nil {
				return host
			}
		}
		return ""
	}
	workloads.NodeIP = nodeIP
	workloads.OnNodePorts = func() { meshMgr.Changed(context.Background()) }
	ingressMgr.CheckPorts = func(ctx context.Context, project string, t ingress.Target) error {
		clashes, err := portTable.CheckTarget(ctx, project, t)
		if err != nil {
			return err
		}
		if len(clashes) > 0 {
			return ports.ErrClash{Clashes: clashes}
		}
		return nil
	}
	workloads.OnChange = func() { certMgr.SetHosts(certHosts(domains.Endpoints())) }
	certMgr.SetHosts(certHosts(domains.Endpoints()))
	gw.AddHooks(workloads.Hooks())
	go workloads.Run(ctx)
	registryHost := func() string {
		if cfg.RegistryPullHost != "" {
			return cfg.RegistryPullHost
		}
		return domains.Endpoints().RegistryHost
	}
	// "@registry/shop/api:tag" in a task definition means the private
	// registry; nodes get a pull-only token for that repository (§5.9).
	upstreams := upstream.New(st, box)
	workloads.ResolveImage = func(image string) (string, string) {
		path, ok := strings.CutPrefix(image, "@registry/")
		if !ok {
			// Third-party registries: stored upstream credentials, if any.
			return image, upstreams.RegistryAuth(context.Background(), image)
		}
		host := registryHost()
		repo := path
		if i := strings.IndexByte(repo, '@'); i >= 0 {
			repo = repo[:i]
		}
		if i := strings.LastIndexByte(repo, ':'); i > strings.LastIndexByte(repo, '/') {
			repo = repo[:i]
		}
		tok, err := regIssuer.IssueTTL("node", []dockerregistry.Access{{Type: "repository", Name: repo, Actions: []string{"pull"}}}, time.Now(), 30*time.Minute)
		if err != nil {
			return host + "/" + path, ""
		}
		authJSON, _ := json.Marshal(map[string]string{"registrytoken": tok})
		return host + "/" + path, base64.URLEncoding.EncodeToString(authJSON)
	}
	// On a private network the registry's certificate is self-signed: nodes
	// are handed it with each pull and Docker trusts it for that registry.
	workloads.RegistryCA = func(ref string) string {
		ep := domains.Endpoints()
		if ep.BaseDomain == "" || !strings.HasPrefix(ref, ep.RegistryHost+"/") {
			return ""
		}
		return platformCA(domain.RegistryHost(ep.BaseDomain))
	}
	disco := discovery.NewManager(st, gw, workloads, log)
	disco.Security = cfg.SecurityGroups
	gw.AddHooks(disco.Hooks())
	go disco.Run(ctx)
	workloads.OnTaskChange = disco.Kick
	prevOnChange := workloads.OnChange
	workloads.OnChange = func() { prevOnChange(); disco.Kick() }
	workloads.DNS = func(nodeID string, sv store.Service) ([]string, []string) {
		nn, err := st.NodeNetwork(context.Background(), nodeID)
		if err != nil || !meshMgr.IsMember(nodeID) {
			return nil, nil // no private network (development): Docker's default DNS
		}
		return []string{mesh.Subnet(nn.SubnetIndex).Addr().Next().String()}, discovery.SearchDomains(sv)
	}
	workload.Discovery = func(sv store.Service) (string, string) { return disco.VIP(sv.ID), discovery.ServiceName(sv) }
	jobMgr := jobs.NewManager(st, gw, workloads, registry, bus, log)
	jobMgr.Hold, jobMgr.ServiceHeld = hold, gate.ServiceHeld
	gw.AddHooks(jobMgr.Hooks())
	jobMgr.OnRunAddress = disco.Kick
	workloads.DeployHooks = jobMgr
	go jobMgr.Run(ctx)
	buildMgr := builds.New(st, box, jobMgr, workloads, regIssuer, bus, log, builds.Config{
		RegistryHost: registryHost, RegistryInsecure: cfg.RegistryInsecure, Node: cfg.BuildNode,
		UpstreamAuths: func() map[string]any { return upstreams.DockerConfigAuths(context.Background()) },
		SelfSignedCA:  platformCA,
	})
	buildMgr.Hold = hold
	dashboardURL := func() string { return domains.Endpoints().DashboardURL }
	gitConns := gitconn.New(st, box, dashboardURL, log)
	buildMgr.Connections, buildMgr.DashboardURL = gitConns, dashboardURL
	gitremote.SelfSignedCA = certMgr.SelfSignedPEM
	go buildMgr.Run(ctx)
	// Task resource samples ride on agent heartbeats (§9.1).
	metricStore := metrics.New(cfg.VictoriaMetricsURL, log)
	go metricStore.Run(ctx)
	// Managed Valkey databases (Phase 12).
	dbMgr := dbs.New(st, gw, workloads, registry, box, bus, log)
	dbMgr.Hold = hold
	dbMgr.DatabaseHeld = func(id string) bool { return gate.DatabaseHeld(id) || mover.DatabaseHeld(id) }
	dbMgr.HeldStatus = func(id string) string {
		if mover.DatabaseHeld(id) {
			return "stopped while the cluster moves to a new server"
		}
		return ""
	}
	// Applications a move kept out are let in once it is over, and not
	// while a rehearsal or a move's new server only verifies.
	dbMgr.Thaw = func(id string) bool { return !gate.Drill() && !mover.DatabaseHeld(id) }
	dbMgr.Drill = gate.Drill
	dbMgr.BackupHeld = func(id string) bool { return gate.BackupHeld(recovery.KindDatabase, id) }
	dbMgr.Standby = standby
	dbMgr.Metrics = metricStore
	dbMgr.Containers = metricStore.Latest
	dbMgr.Rates = metricStore.Rates
	dbMgr.BaseDomain = domains.Base
	dbMgr.PublicPortRange = [2]int{dbLo, dbHi}
	dbMgr.Ports = portTable
	portTable.Sources = append(portTable.Sources, dbMgr.PortWants)
	dbMgr.PostgresImages, err = postgresImages(cfg.PostgresImage)
	if err != nil {
		return err
	}
	dbMgr.OnChange = disco.Kick
	dbMgr.OnNetworkChange = func() {
		certMgr.SetHosts(certHosts(domains.Endpoints()))
		meshMgr.Changed(context.Background())
	}
	dbMgr.DNS = func(nodeID, project, env string) ([]string, []string) {
		nn, err := st.NodeNetwork(context.Background(), nodeID)
		if err != nil || !meshMgr.IsMember(nodeID) {
			return nil, nil
		}
		search := []string{env + "." + project + "." + discovery.Zone, project + "." + discovery.Zone, discovery.Zone}
		if project == "" { // standalone
			search = []string{"db." + discovery.Zone, discovery.Zone}
		}
		return []string{mesh.Subnet(nn.SubnetIndex).Addr().Next().String()}, search
	}
	// The managed PostgreSQL images come with the release and are loaded
	// into the built-in registry the first time a database needs one.
	dbMgr.ResolveImage = workloads.ResolveImage
	dbMgr.RegistryCA = workloads.RegistryCA
	seeder := &sysimage.Seeder{
		Registry: &dockerregistry.Browser{URL: "http://" + system.RegistryAddr, Issuer: regIssuer},
		Source:   upgrade.Source{Base: cfg.ReleaseURL},
		Version:  version.Version,
		Dir:      filepath.Join(cfg.DownloadsDir, "images"),
		WorkDir:  filepath.Join(cfg.DataDir, "images"),
		Log:      log,
	}
	dbMgr.ImageReady = seeder.Ensure
	gw.AddHooks(dbMgr.Hooks())
	// A rehearsal, a move's new server while it verifies, and a controller
	// that handed the cluster over take only this server's own agent.
	gw.SetAllow(func(n store.Node) bool {
		return n.Name == LocalNodeName || (!gate.Drill() && !mover.Retired())
	})
	volumes := &recovery.NodeTracker{} // which data each node still holds
	gw.AddHooks(volumes.Hooks())
	disco.Databases = dbMgr
	workloads.ExtraUsage = dbMgr.Usage
	// Public databases' names and ports: the lists built so far lacked them,
	// which dropped their certificates after every controller restart.
	dbRef.Store(dbMgr)
	dbMgr.OnNetworkChange()
	go dbMgr.Run(ctx)
	gw.AddHooks(agentgw.Hooks{OnHeartbeat: func(node store.Node, hb *agentv1.Heartbeat) {
		metricStore.Add(node.Name, hb.GetTasks())
		metricStore.AddNode(node.Name, hb)
	}})
	// Labels for Traefik's request metrics (§5.7): services by ID, custom
	// domains by route name.
	serviceNames := func(ctx context.Context) map[string]metrics.ServiceName {
		out := map[string]metrics.ServiceName{}
		svcs, _ := st.ListServices(ctx)
		for _, sv := range svcs {
			out[sv.ID] = metrics.ServiceName{ID: sv.ID, Project: sv.Project, Environment: sv.Environment, Name: sv.Name}
		}
		doms, _ := st.ListDomains(ctx, "")
		for _, d := range doms {
			if n, ok := out[d.ServiceID]; ok {
				out[workload.DomainRouteName(d.ID)] = n
			}
		}
		return out
	}
	if cfg.SystemTasks {
		// Traefik's request metrics, labelled with SynCloud's names (§5.7).
		go metricStore.ScrapeTraefik(ctx, "http://"+cfg.TraefikAdmin+"/metrics", LocalNodeName, serviceNames, 10*time.Second)
	}
	pools := nodepool.New(st, box, registry, workloads, bus, log)
	pools.Hold = hold
	pools.Standby = standby
	if err := pools.Reload(ctx); err != nil {
		return fmt.Errorf("load node pools: %w", err)
	}
	poolsRef.Store(pools)
	// Fill the port table from the existing ports, now that the edge pools
	// are known, before the API can claim one (the first start after the
	// upgrade finds it empty).
	if err := portTable.Sync(ctx); err != nil {
		return fmt.Errorf("port table: %w", err)
	}
	go portTable.Run(ctx)
	pools.ControllerURL = func() string { return domains.Endpoints().DashboardURL }
	pools.Pin = func() string { return certMgr.Pin(domains.Endpoints().BaseDomain) }
	workloads.NodePool = pools.PoolOf
	dbMgr.S3 = func(ctx context.Context, ref string) (dbs.S3Access, error) {
		c, err := s3Mgr.Credentials(ctx, ref)
		return dbs.S3Access{URL: c.URL, Region: c.Region, AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, PathStyle: c.PathStyle}, err
	}
	workloads.S3Bindings = func(ctx context.Context, serviceID string) ([]workload.S3Ref, error) {
		bs, err := st.ServiceS3Bindings(ctx, serviceID)
		if err != nil {
			return nil, err
		}
		var refs []workload.S3Ref
		for _, b := range bs {
			refs = append(refs, workload.S3Ref{Endpoint: b.Endpoint, Bucket: b.Bucket, Prefix: b.Prefix, EnvPrefix: b.EnvPrefix})
		}
		return refs, nil
	}
	workloads.S3Env = func(ctx context.Context, ref workload.S3Ref) (map[string]string, error) {
		c, err := s3Mgr.Credentials(ctx, ref.Endpoint)
		if err != nil {
			return nil, err
		}
		return s3.Env(ref.EnvPrefix, ref.Bucket, ref.Prefix, c), nil
	}
	edgeFn := func(id string) bool { _, role := pools.PoolOf(id); return role == "edge" }
	edgeCheck.Store(&edgeFn)
	go pools.Run(ctx)
	quotas := quota.New(st, workloads, metricStore, log)
	workloads.Admit = quotas.Admit
	workloads.AdmitCount = quotas.AdmitCount
	jobMgr.AdmitCount = quotas.AdmitCount
	buildMgr.BuildSlots = quotas.BuildSlots
	go quotas.Run(ctx)
	autoscaler := autoscale.New(st, workloads, metricStore, bus, log)
	autoscaler.Hold = hold
	go autoscaler.Run(ctx)
	// Marks the uptime monitor's probes, which Traefik routes apart so they
	// never count as traffic (a new one each start is fine).
	probeToken := rand.Text()
	healthMon := health.New(st, workloads, bus, log, health.Config{
		BaseDomain: domains.Base, HTTPAddr: cfg.PublicHTTP, HTTPSAddr: cfg.PublicHTTPS, VictoriaMetricsURL: cfg.VictoriaMetricsURL,
		ProbeToken: probeToken, MeshPath: meshMgr.PathTo,
	})
	go healthMon.Run(ctx)
	go workloads.RunImageWatch(ctx) // auto-deploy new pushes of image services' tags
	if cfg.CentralProbes {
		workloads.Reachable = healthMon.TaskReachable
		workload.CentralCheck = func(id string) (string, string) {
			if c := healthMon.TaskCheckOf(id); c != nil {
				return c.State, c.Error
			}
			return "", ""
		}
		go healthMon.RunTaskProbes(ctx)
	}
	execs := execrelay.New(gw)
	gitServer.Conns, gitServer.Exec, gitServer.Sys = gitConns, execs, sysMgr
	gitServer.OnChange = func() {
		sysMgr.SetConfig(sysCfg(domains.Endpoints()))
		certMgr.SetHosts(certHosts(domains.Endpoints()))
	}
	go gitServer.Run(ctx)
	gw.AddHooks(execs.Hooks())
	nodeDocker := nodedocker.New(gw)
	gw.AddHooks(nodeDocker.Hooks())
	regBrowser := &dockerregistry.Browser{URL: "http://" + system.RegistryAddr, Issuer: regIssuer}
	// What an image's tag points to now, for pinning revisions to a digest:
	// the built-in registry directly, others with stored upstream credentials.
	digests := &imageref.Resolver{Creds: upstreams.Credential}
	workloads.ResolveDigest = func(ctx context.Context, image string) (string, error) {
		path, ok := strings.CutPrefix(image, sysimage.RegistryPrefix)
		if !ok {
			return digests.Digest(ctx, image)
		}
		repo, tag := path, "latest"
		if i := strings.LastIndexByte(path, ':'); i > strings.LastIndexByte(path, '/') {
			repo, tag = path[:i], path[i+1:]
		}
		d, err := regBrowser.Digest(ctx, repo, tag)
		if errors.Is(err, dockerregistry.ErrManifestNotFound) {
			return "", fmt.Errorf("%w: %s", imageref.ErrNotFound, image)
		}
		return d, err
	}
	// Push, pull and delete notifications from the registry (§5.9).
	regEvents := &dockerregistry.Events{
		Store: st, Token: traefikToken, TokenHeader: system.TraefikTokenHeader, Log: log,
		OnEvent: func(repos []string) {
			bus.Publish("registry.event", repos)
			workloads.KickImageWatch() // a push may be a new version of a watched image
		},
	}
	go regEvents.Prune(ctx)
	// Lifecycle policies and garbage collection need the registry system task.
	var regMaint *regmaint.Manager
	if cfg.SystemTasks {
		regMaint = regmaint.New(st, regBrowser, sysMgr, execs, workloads, bus, log)
		regMaint.Hold = hold
		regMaint.Standby = standby
		regMaint.RegistryHosts = func() []string { return []string{registryHost(), domains.Endpoints().RegistryHost} }
		workloads.ImageAvailable = regMaint.ImageAvailable
		regMaint.StorageSize = func(ctx context.Context) (int64, error) {
			if n, ok, err := regStorage.S3Size(ctx); ok {
				return n, err
			}
			return regMaint.DiskSize(ctx)
		}
		go regMaint.Run(ctx)
		regStorage.Sys, regStorage.Maint, regStorage.Bus = sysMgr, regMaint, bus
		regStorage.Main = regBrowser
		regStorage.Copy = &dockerregistry.Browser{URL: "http://" + system.RegistryCopyAddr, Issuer: regIssuer}
		regStorage.OnChange = func() { sysMgr.SetConfig(sysCfg(domains.Endpoints())) }
	}
	logStore := logs.New(st, cfg.VictoriaLogsURL, log)
	logStore.OnIngest = quotas.AddLogBytes
	gw.AddHooks(agentgw.Hooks{OnLogs: logStore.OnLogs})
	go logStore.Run(ctx)
	fwStats := fwstats.New(st, metricStore, logStore, log)
	gw.AddHooks(agentgw.Hooks{OnHeartbeat: fwStats.OnHeartbeat})
	alertMgr := alerts.New(st, box, metricStore, logStore, healthMon, bus, log)
	alertMgr.Hold = hold
	// Notifications still go out while ownership merely cannot be confirmed.
	alertMgr.Standby = func() (string, bool) {
		if b := ownerRef.Load(); b != nil {
			return b.Silenced()
		}
		return "the controller is starting", true
	}
	alertMgr.DashboardURL = func() string { return domains.Endpoints().DashboardURL }
	alertMgr.Brand = func() (string, []byte) {
		if imgs := brand.Images(); imgs != nil {
			return brand.Get().Name, imgs.Logo
		}
		logo, _ := fs.ReadFile(web.FS(), "logo-square.png")
		return brand.Get().Name, logo
	}
	alertMgr.Sources = alerts.Sources{
		Databases: func(ctx context.Context) ([]alerts.DatabaseState, error) {
			views, err := dbMgr.List(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]alerts.DatabaseState, 0, len(views))
			for _, v := range views {
				out = append(out, alerts.DatabaseState{ID: v.ID, Name: v.Name, Project: v.Project, Environment: v.Environment, Engine: v.Engine, Health: v.Health, Reason: v.Trouble()})
			}
			return out, nil
		},
		ServiceRecovered: workloads.Recovered,
		ControllerDisk: func() (uint64, uint64, error) {
			var fsStat syscall.Statfs_t
			if err := syscall.Statfs(cfg.DataDir, &fsStat); err != nil {
				return 0, 0, err
			}
			total := fsStat.Blocks * uint64(fsStat.Bsize)
			return total - fsStat.Bavail*uint64(fsStat.Bsize), total, nil
		},
	}
	if cfg.SystemTasks {
		alertMgr.Sources.Components = func() []alerts.ComponentState {
			var out []alerts.ComponentState
			for _, t := range sysMgr.List() {
				out = append(out, alerts.ComponentState{ID: t.TaskID, Name: t.Name, State: t.State, Error: t.Error})
			}
			if e := edgesRef.Load(); e != nil {
				out = append(out, ingressComponents(ingressMgr, e)...)
			}
			for _, c := range protect.Components() {
				out = append(out, alerts.ComponentState{ID: c.ID, Name: c.Name, State: c.State, Error: c.Error})
			}
			return out
		}
	}
	// The default System rules and Admins channel, once the root user exists.
	ensureAlertDefaults := func() {
		if root, err := st.RootUser(ctx); err == nil {
			if err := alertMgr.EnsureDefaults(ctx, root.Email); err != nil {
				log.Warn("create the default alert rules", "err", err)
			}
		}
	}
	ensureAlertDefaults()
	go alertMgr.Run(ctx)
	workload.Endpoints = func(sv store.Service, spec workload.Spec, custom []store.Domain, routing []store.PortRouting) []string {
		scheme, port, base := "https", httpsPort, domains.Base()
		if base == "" {
			scheme, port = "http", devPort(httpPort)
		}
		out := workload.ServiceEndpoints(sv, spec, base, scheme, port, routing)
		if opens := spec.NodePorts(); len(opens) > 0 {
			tasks, _ := st.ServiceTasks(context.Background(), sv.ID, 0)
			for _, t := range tasks {
				ip := nodeIP(t.NodeID)
				if t.State != store.TaskRunning || ip == "" {
					continue
				}
				for _, p := range opens {
					out = append(out, p.Protocol+"://"+net.JoinHostPort(ip, p.Range()))
				}
			}
		}
		for _, d := range custom {
			if d.RedirectTo != "" {
				continue // not an address of the service
			}
			u := scheme + "://" + d.Host
			if port != "" {
				u += ":" + port
			}
			out = append(out, u+d.Path)
		}
		for _, r := range routing {
			for _, p := range spec.Ports {
				if p.Name == r.PortName && r.PublicPort > 0 && !p.NodeIP && spec.Network != workload.NetworkHost {
					u := p.Protocol
					if p.Protocol == "http" && r.TLS == workload.TLSTerminate {
						u = "https"
					}
					out = append(out, u+"://"+workload.PublicAddress(ingressMgr.Base(sv.Project, base), r.PublicPort))
				}
			}
		}
		return out
	}
	domains.OnChange(func(ep domain.Endpoints) {
		log.Info("base domain changed", "domain", ep.BaseDomain, "dashboard", ep.DashboardURL)
		sysMgr.SetConfig(sysCfg(ep)) // the registry's token realm follows the domain
		certMgr.SetHosts(certHosts(ep))
		gitServer.Kick() // its address follows the domain
		bus.Publish("domain.updated", ep)
	})
	go certMgr.Run(ctx)

	if httpsPort == "443" {
		httpsPort = ""
	}
	meshControllerURL := func() string { return "http://" + net.JoinHostPort(mesh.MeshAddr(1).String(), portOf(cfg.Listen)) }
	// Replicas run on edge pool nodes and on the projects' load balancers.
	edgePool := func(id string) bool { _, role := pools.PoolOf(id); return role == "edge" }
	replicaNodes := func() []nodes.View {
		out := pools.EdgeNodes()
		assigned := ingressMgr.Assigned()
		for _, v := range registry.List() {
			if _, ok := assigned[v.Name]; ok && v.Name != mesh.ControllerNode && !edgePool(v.ID) {
				out = append(out, v)
			}
		}
		return out
	}
	edges := edge.New(st, gw, metricStore, serviceNames, edge.Config{Image: system.ImageTraefik, TraefikToken: traefikToken, TokenHeader: system.TraefikTokenHeader, ControllerURL: meshControllerURL,
		Edges: replicaNodes, EdgePool: edgePool, Projects: func(name string) []string { return ingressMgr.Assigned()[name] }, Settings: traefikExtras.Settings, DatabaseEntrypoints: map[string]string{"valkey": ":6379", "postgres": ":5432"},
		ServiceEntrypoints: serviceEntrypoints}, log)
	gw.AddHooks(edges.Hooks())
	go edges.Run(ctx)
	edgesRef.Store(edges)
	// A project's ingress changed: new hosts and certificates, replicas on
	// its nodes, firewalls opening 80/443 there.
	ingressMgr.OnChange = func() {
		if err := portTable.Sync(ctx); err != nil {
			log.Error("port table", "err", err)
		}
		workloads.InvalidateRoutes()
		certMgr.SetHosts(certHosts(domains.Endpoints()))
		edges.Refresh(ctx)
		meshMgr.Changed(context.Background())
	}
	go ingressMgr.Run(ctx)
	// The system specs were first rendered before the workload manager
	// existed: render them again with the public ports' entrypoints before
	// any agent connects, or Traefik would restart without them.
	sysMgr.SetConfig(sysCfg(domains.Endpoints()))
	// A public port added or removed: Traefik replicas get new entrypoints
	// (they restart) and the host firewalls follow.
	workloads.OnPublicPorts = func() {
		sysMgr.SetConfig(sysCfg(domains.Endpoints()))
		edges.Refresh(ctx)
		meshMgr.Changed(context.Background())
	}
	// A database's public ports also become entrypoints (Phase 18).
	dbMgr.OnNetworkChange = func() {
		certMgr.SetHosts(certHosts(domains.Endpoints()))
		workloads.OnPublicPorts()
	}
	traefikProvider := &traefik.Provider{
		Token: traefikToken, TokenHeader: system.TraefikTokenHeader, ControllerURL: controllerURL,
		RegistryURL: "http://" + system.RegistryAddr, RegistryEntrypoint: system.RegistryEntrypointAddr, BaseDomain: domains.Base, HTTPSPort: httpsPort,
		ServiceRoutes: func() []traefik.ServiceRoute {
			base := domains.Base()
			return ingressRoutes(workloads.Routes(context.Background(), base), ingressMgr, base, traefikExtras.Chain, protect.Protection)
		},
		EdgePool: func(name string) bool {
			for _, v := range registry.List() {
				if v.Name == name {
					return edgePool(v.ID)
				}
			}
			return false
		},
		Middlewares: func() map[string]traefik.Middleware {
			out := traefikExtras.Definitions()
			for k, v := range protect.Middlewares() {
				out[k] = v
			}
			return out
		},
		Settings:          traefikExtras.Settings,
		GitHost:           gitServer.PublicHost,
		GitServerURL:      "http://" + system.GitServerAddr,
		ProbeToken:        probeToken,
		MeshControllerURL: meshControllerURL,
		Custom:            traefikExtras.Custom,
		TCPRoutes: func() []traefik.TCPRoute {
			var out []traefik.TCPRoute
			for _, r := range dbMgr.PublicRoutes(context.Background(), domains.Base()) {
				out = append(out, traefik.TCPRoute{Name: r.Name, Entrypoint: r.Entrypoint, Host: r.Host, Servers: r.Servers, Allow: r.Allow, Plain: r.Plain})
			}
			for _, r := range workloads.PublicRoutes(context.Background()) {
				if r.Protocol == "tcp" {
					t := ingressMgr.Ports(r.Project)
					// Raw bytes by default; TLS at the load balancer and
					// PROXY protocol (v2) when the port asks for them.
					out = append(out, traefik.TCPRoute{Name: r.Name, Entrypoint: r.Entrypoint(), Servers: r.Servers, Allow: r.Allow,
						Plain: r.TLS != workload.TLSTerminate, ProxyProtocol: r.ProxyProtocol, ProxyVersion: 2, Ingress: &t})
				}
			}
			if host := agentHost(domains.Base()); host != "" && cfg.AgentProxyListen != "" {
				// Agents reach the gateway on 443 too, so a blocked 7443 can't stop a join.
				out = append(out, traefik.TCPRoute{Name: traefik.AgentRouteName, Entrypoint: "websecure", Host: host,
					Servers: []string{cfg.AgentProxyListen}, Passthrough: true, ProxyProtocol: true})
			}
			return out
		},
		UDPRoutes: func() []traefik.UDPRoute {
			var out []traefik.UDPRoute
			for _, r := range workloads.PublicRoutes(context.Background()) {
				if r.Protocol == "udp" {
					t := ingressMgr.Ports(r.Project)
					out = append(out, traefik.UDPRoute{Name: r.Name, Entrypoint: r.Entrypoint(), Servers: r.Servers, Ingress: &t})
				}
			}
			return out
		},
		Certificates: func() []traefik.Certificate {
			var out []traefik.Certificate
			for _, p := range certMgr.Pairs() {
				out = append(out, traefik.Certificate{CertFile: p.CertPEM, KeyFile: p.KeyPEM})
			}
			return out
		},
		// Clients without SNI (redis-cli, older libpq) on a database port get
		// the platform's certificate, a valid chain, not Traefik's own.
		DefaultCertificate: func() *traefik.Certificate {
			p, ok := certMgr.PairFor(domains.Base())
			if !ok {
				return nil
			}
			return &traefik.Certificate{CertFile: p.CertPEM, KeyFile: p.KeyPEM}
		},
	}

	backups := backup.NewManager(st, box, cfg.DataDir, bus, log)
	backups.HoldPrune = func() bool { return hold(recovery.HoldPrune) }
	backups.Retired = mover.Retired
	backups.Drill = gate.Drill
	backups.Connection, backups.Connections = backupConnection(s3Mgr), backupConnections(s3Mgr)
	// A restore on a new server needs the controller's settings too.
	backups.HostFiles = map[string]string{"host/controller.env": controllerEnvFile}
	backups.Register = func(ctx context.Context, c backup.Creds) (string, error) {
		e, err := s3Mgr.Put(ctx, "", s3.EndpointInput{Name: c.Name, URL: c.URL, Region: c.Region,
			AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, PathStyle: c.PathStyle})
		return e.ID, err
	}
	// Changes a restore must not lose are backed up at once.
	dbMgr.OnLifecycle = backups.Kick
	dbMgr.Recovery = backups.Recovery
	gitServer.Storage, gitServer.S3, gitServer.OnKey = backups.Recovery, s3Mgr.Client, backups.Kick
	s3Changed := s3Mgr.OnChange
	s3Mgr.OnChange = func(id string) {
		if s3Changed != nil {
			s3Changed(id)
		}
		backups.Kick()
	}
	regInUse := s3Mgr.InUse
	s3Mgr.InUse = func(ctx context.Context, id string) string {
		if by := regInUse(ctx, id); by != "" {
			return by
		}
		if by := backups.EndpointInUse(ctx, id); by != "" {
			return by
		}
		return dbMgr.EndpointInUse(ctx, id)
	}
	backups.Address = func() string {
		if cfg.AgentAdvertise != "" {
			return cfg.AgentAdvertise
		}
		return publicIP
	}
	if err := backups.Load(ctx); err != nil {
		return fmt.Errorf("load backup settings: %w", err)
	}
	// Who owns the recovery storage is read before anything writes outside.
	go func() {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if _, err := backups.CheckOwner(cctx); err != nil {
			log.Warn("check who owns the recovery storage", "err", err)
		}
		ownerRef.Store(backups)
		certMgr.Kick()
	}()
	go backups.Run(ctx)
	// Everything is backed up to the recovery storage by default; the
	// protection page and the "Data at risk" alert show what is not.
	var protectRegistry dr.Registry
	if cfg.SystemTasks {
		protectRegistry = regStorage // only a real registry can be moved
	}
	drm := dr.New(backups, dbMgr, protectRegistry, gitServer, log)
	drm.Hold = hold
	drm.NodeAddresses = func(ctx context.Context) []string {
		nets, err := st.ListNodeNetworks(ctx)
		if err != nil {
			return nil
		}
		var out []string
		for _, n := range nets {
			if n.Endpoint != "" {
				out = append(out, n.Endpoint)
			}
		}
		return out
	}
	go drm.Run(ctx)
	alertMgr.Sources.Protection = func(ctx context.Context) []alerts.AtRisk {
		var out []alerts.AtRisk
		for _, it := range drm.Items(ctx) {
			if it.State == dr.StateAtRisk {
				out = append(out, alerts.AtRisk{Key: it.Kind + "/" + it.ID, Label: it.Kind + " " + it.Name, Reason: it.Reason})
			}
		}
		return out
	}
	alertMgr.Sources.Backup = func() alerts.BackupState {
		_, on := backups.Config()
		b := backups.Status()
		return alerts.BackupState{Configured: on, LastRunAt: b.LastRunAt, LastSuccessAt: b.LastSuccessAt, LastError: b.LastError}
	}

	// Cloud Shell runs on the controller node and reaches the API over the
	// private network (the listener below).
	shellSynctl := cfg.ShellSynctl
	if shellSynctl == "" {
		if p := filepath.Join(cfg.DownloadsDir, "synctl-linux-"+runtime.GOARCH); fileExists(p) {
			shellSynctl = p
		}
	}
	shells := shell.New(gw, shell.Config{
		Image: cfg.ShellImage, Synctl: shellSynctl,
		Endpoint: func() string { return "http://" + net.JoinHostPort(mesh.MeshAddr(1).String(), portOf(cfg.Listen)) },
		Node: func() (store.Node, bool) {
			n, err := st.NodeByName(context.Background(), mesh.ControllerNode)
			return n, err == nil
		},
	}, log)
	gw.AddHooks(shells.Hooks())
	go shells.Run(ctx)

	upgrades := &upgrade.Service{
		DataDir: cfg.DataDir, DBPath: cfg.DBPath(), Downloads: cfg.DownloadsDir, Source: upgrade.Source{Base: cfg.ReleaseURL},
		Channel: cfg.ReleaseChannel, Current: version.Version, Settle: cfg.UpgradeSettle, Snapshot: snapshotDB(cfg.DBPath()),
	}
	// Workers try Traefik on 443 first (agent.<domain>, then the controller's
	// address with that name), the direct port last. The controller's own
	// agent stays off Traefik, which it runs: it uses loopback.
	gatewayEndpoints := func(node string) []api.GatewayEndpoint {
		var out []api.GatewayEndpoint
		add := func(e api.GatewayEndpoint) {
			if !slices.Contains(out, e) {
				out = append(out, e)
			}
		}
		if node == LocalNodeName {
			add(api.GatewayEndpoint{Address: loopbackURLHost(cfg.AgentListen)})
		} else if host := agentHost(domains.Base()); host != "" && cfg.AgentProxyListen != "" && cfg.SystemTasks {
			port := portOf(cfg.PublicHTTPS)
			add(api.GatewayEndpoint{Address: net.JoinHostPort(host, port), ServerName: host})
			if !isLoopback(gwHost) && net.ParseIP(gwHost) != nil && !net.ParseIP(gwHost).IsUnspecified() {
				add(api.GatewayEndpoint{Address: net.JoinHostPort(gwHost, port), ServerName: host})
			}
		}
		add(api.GatewayEndpoint{Address: cfg.AgentAdvertise})
		return out
	}
	gw.SetEndpoints(func(n store.Node) []*agentv1.GatewayEndpoint {
		var out []*agentv1.GatewayEndpoint
		for _, e := range gatewayEndpoints(n.Name) {
			out = append(out, &agentv1.GatewayEndpoint{Address: e.Address, ServerName: e.ServerName})
		}
		return out
	})
	// A recovery set up by `syncloud-controller recover` runs by itself.
	images := recoveryImages{st: st, wl: workloads, builds: buildMgr}
	// Where workers find this controller, kept in the recovery storage: they
	// read it when they can no longer reach it (after a recovery elsewhere).
	publishAddress := func(ctx context.Context) error {
		where := ctladdr.Address{Controller: domains.Endpoints().DashboardURL}
		for _, e := range gatewayEndpoints("") {
			where.Gateways = append(where.Gateways, ctladdr.Endpoint{Address: e.Address, ServerName: e.ServerName})
		}
		return backups.PublishAddress(ctx, where, ca.Sign)
	}
	gw.SetFollow(func(ctx context.Context) *agentv1.FollowAddress {
		if gate.Drill() || mover.Retired() {
			return nil
		}
		link, cluster, expires, err := backups.AddressLink(ctx)
		if err != nil {
			return nil
		}
		return &agentv1.FollowAddress{Url: link, ClusterId: cluster, ExpiresUnix: expires.Unix()}
	})
	go keepAddressPublished(ctx, gate, publishAddress, log)
	platform := recoveryPlatform{backups: backups, dbs: dbMgr, publish: publishAddress}
	if cfg.SystemTasks {
		images.browser, platform.sys = regBrowser, sysMgr
	}
	recoveryRun := &recovery.Runner{
		Gate: gate, Platform: platform, Databases: dbMgr, Apps: recoveryApps{st: st, wl: workloads},
		Images: images, Git: recoveryGit{gitServer}, DNS: dnsSvc,
		Nodes:    func(context.Context) dbs.NodeReport { return volumes.Report(registry.List()) },
		NodeWait: nodeWait(),
		Finished: func(context.Context) {
			// Everything runs again: back it up and carry on as usual.
			certMgr.Kick()
			gitServer.Kick()
			backups.Kick()
			workloads.EnqueueAll()
		},
		Log: log,
	}
	if gate.State().Move != nil {
		// This controller is taking over from one that still runs.
		recoveryRun.Switch = moveSwitch{gate: gate, box: box, dataDir: cfg.DataDir}
		recoveryRun.Switched = func(context.Context) {
			// What the rehearsal switched off comes back.
			if cfg.SystemTasks {
				sysMgr.SetConfig(sysCfg(domains.Endpoints()))
			}
			gitServer.Kick()
			certMgr.Kick()
		}
	}
	go recoveryRun.Run(ctx)
	// Planned moves: what is stopped here, and in which order.
	moveDBs := moveDatabases{m: dbMgr, st: st}
	moving := moveCluster{
		st: st, nodes: registry.List,
		volumes:    func() map[string]map[string]bool { return volumes.Report(registry.List()).Volumes },
		databases:  moveDBs.MoveList,
		protection: drm.Items,
		standby:    backups.Standby,
		recovering: gate.Active,
		backups:    backups,
		retire: func() {
			gw.Disconnect(func(n store.Node) bool { return n.Name != LocalNodeName })
		},
	}
	var gitSys *system.Manager
	if cfg.SystemTasks {
		gitSys = sysMgr
	}
	git := newMoveGit(gitServer, gitSys, func() {
		if cfg.SystemTasks {
			sysMgr.SetConfig(sysCfg(domains.Endpoints()))
		}
	})
	mover.Databases, mover.Apps, mover.Git, mover.Cluster, mover.Uses = moveDBs, moveApps{st: st, wl: workloads}, git, moving, moveUses
	mover.Resume(ctx)
	agentRollout := rollout.New(gw, registry, cfg.DownloadsDir, version.Version, log)
	go gc.Run(ctx, st, cfg.DataDir, store.DefaultRetention, log)
	gw.AddHooks(agentRollout.Hooks())

	api.CLICommands = cli.OperationCommands
	srv := api.New(api.Options{
		Store: st, Secrets: box, CA: ca, Nodes: registry, GatewayAddr: cfg.AgentAdvertise, GatewayEndpoints: gatewayEndpoints,
		System: sysMgr, Registry: regIssuer,
		Internal: map[string]http.Handler{
			"GET /internal/traefik/config":      traefikProvider,
			"POST " + system.RegistryEventsPath: regEvents,
			"GET " + certs.ChallengePrefix:      certMgr,
		},
		Domains: domains, Detector: detector, Certs: certMgr, Backups: backups, DR: drm, Recovery: recoveryRun, Move: mover, Mesh: meshMgr,
		DownloadsDir: cfg.DownloadsDir, Workloads: workloads, Databases: dbMgr, Logs: logStore, Exec: execs, NodeDocker: nodeDocker, Jobs: jobMgr, Health: healthMon,
		RegistryBrowser:  regBrowser,
		RegistryMaint:    regMaint,
		RegistryStorage:  regStorageIfMaint(regMaint, regStorage),
		Upstreams:        upstreams,
		RegistryHosts:    func() []string { return []string{registryHost(), domains.Endpoints().RegistryHost} },
		Builds:           buildMgr,
		GitConnections:   gitConns,
		GitServer:        gitServer,
		Metrics:          metricStore,
		Autoscaler:       autoscaler,
		Alerts:           alertMgr,
		SecurityGroups:   cfg.SecurityGroups,
		OnSecurityChange: disco.Kick,
		FirewallStats:    fwStats,
		Quotas:           quotas,
		Shell:            shells,
		Pools:            pools,
		Edges:            edges,
		Ingress:          ingressMgr,
		HostFirewall:     hostFW,
		Ports:            portTable,
		DNS:              dnsSvc,
		Protection:       protect,
		Upgrades:         upgrades,
		S3:               s3Mgr,
		AgentRollout:     agentRollout,
		Discovery:        disco,
		Traefik:          traefikProvider,
		TraefikExtras:    traefikExtras,
		OnTraefikSettings: func() {
			sysMgr.SetConfig(sysCfg(domains.Endpoints()))
			edges.Refresh(ctx)
		},
		ControllerSchedulable: cfg.ControllerSchedulable,
		ACME:                  api.ACMEInfo{Enabled: cfg.ACME, DirectoryURL: cfg.ACMEDirectory, Email: cfg.ACMEEmail},
		Branding:              brand,
		OnSetup: func() {
			ensureAlertDefaults()
			_ = os.Remove(filepath.Join(cfg.DataDir, setupTokenFile))
			_ = os.Remove(filepath.Join(cfg.DataDir, recoveryKeyFile))
		},
		Bus: bus, Log: log, Web: web.FS(),
	})
	go func() {
		if err := gw.Serve(ctx, ca, cfg.AgentListen, cfg.AgentProxyListen, []string{gwHost, "localhost", "127.0.0.1"}); err != nil {
			log.Error("agent gateway stopped", "err", err)
			stop()
		}
	}()
	go registry.Run(ctx)

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	if err := upgrade.WriteRunInfo(filepath.Join(cfg.DataDir, upgrade.RunInfoFile), controllerURL+"/api/v1/system/health"); err != nil {
		log.Warn("record run info (upgrades need it)", "err", err)
	}
	log.Info("controller started", "version", version.Version, "listen", ln.Addr().String(), "data", cfg.DataDir)
	if token != "" {
		printSetupBanner(cfg.DataDir, domains.Endpoints().DashboardURL, token, recoveryKey)
	} else if recoveryKey != "" {
		// The key itself is never logged: logs leave the host.
		log.Warn("a recovery key was created for this install; it is needed to restore backups and is shown only in this file, which setup removes: save it offline",
			"file", filepath.Join(cfg.DataDir, recoveryKeyFile))
	}

	go publishControllerStats(ctx, bus, metricStore)
	go cleanupSessions(ctx, st, log)

	errc := make(chan error, 1)
	go func() { errc <- httpSrv.Serve(ln) }()
	go serveOnMesh(ctx, cfg.Listen, httpSrv, log)

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			return err
		}
	}
	return nil
}

// Files install.sh reads to show the first-run secrets (both 0600).
const (
	setupTokenFile  = "setup-token"
	recoveryKeyFile = "recovery-key"
)

func printSetupBanner(dataDir, url, token, recoveryKey string) {
	line := func(label, v string) { fmt.Fprintf(os.Stderr, "  %-14s %s\n", label, v) }
	fmt.Fprintln(os.Stderr, "\n  SynCloud is ready for setup")
	fmt.Fprintln(os.Stderr, "  "+strings.Repeat("─", 66))
	line("Dashboard:", url)
	line("Setup token:", token+"  (valid 1 hour; restart for a new one)")
	if recoveryKey != "" {
		// Only on a terminal: under systemd stderr goes to the journal, and
		// install.sh shows the key from the file instead.
		if term.IsTerminal(int(os.Stderr.Fd())) {
			line("Recovery key:", recoveryKey)
		} else {
			line("Recovery key:", "in "+filepath.Join(dataDir, recoveryKeyFile)+" (removed when setup completes)")
		}
		fmt.Fprintln(os.Stderr, "\n  The recovery key is needed to restore backups. It is shown only now and")
		fmt.Fprintln(os.Stderr, "  is not stored: save it offline. Setup asks for its last 6 characters.")
		fmt.Fprintln(os.Stderr, "  A new one can be made on this host: syncloud-controller recovery-key rotate")
	}
	fmt.Fprintln(os.Stderr, "  "+strings.Repeat("─", 66)+"\n")
}

// ControllerStats is published on the bus every few seconds; the dashboard's
// overview charts it until node metrics exist (Phase 1).
type ControllerStats struct {
	Goroutines int     `json:"goroutines"`
	HeapMB     float64 `json:"heapMB"`
	UptimeSec  int64   `json:"uptimeSec"`
}

// publishControllerStats streams the controller's own stats every 2s and
// stores them every 10s for the Overview's history.
func publishControllerStats(ctx context.Context, bus *events.Bus, ms *metrics.Store) {
	start := time.Now()
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	var m runtime.MemStats
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			runtime.ReadMemStats(&m)
			if n%5 == 0 {
				_ = ms.RecordController(ctx, m.HeapAlloc, runtime.NumGoroutine())
			}
			bus.Publish("controller.stats", ControllerStats{
				Goroutines: runtime.NumGoroutine(),
				HeapMB:     float64(m.HeapAlloc) / (1 << 20),
				UptimeSec:  int64(time.Since(start).Seconds()),
			})
		}
	}
}

func cleanupSessions(ctx context.Context, st *store.Store, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := st.DeleteExpiredJoinTokens(ctx, time.Now()); err != nil {
				log.Warn("cleanup join tokens", "err", err)
			}
			if n, err := st.DeleteExpiredSessions(ctx, time.Now()); err != nil {
				log.Warn("cleanup sessions", "err", err)
			} else if n > 0 {
				log.Debug("expired sessions removed", "count", n)
			}
		}
	}
}

// LocalNodeName is the controller's own node (§6.4).
const LocalNodeName = "ctl-0"

// ensureLocalJoinToken writes a single-use join token for the controller's own
// agent to <data>/local-join.token (0600) until node ctl-0 exists. The agent on
// this host joins with: syncloud-agent join --token-file <data>/local-join.token --name ctl-0
func ensureLocalJoinToken(ctx context.Context, st *store.Store, dataDir string) error {
	path := filepath.Join(dataDir, "local-join.token")
	if _, err := st.NodeByName(ctx, LocalNodeName); err == nil {
		_ = os.Remove(path)
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	tok := auth.NewToken("SYN-JOIN-")
	now := time.Now()
	err := st.CreateJoinToken(ctx, store.JoinToken{
		ID: auth.NewID("jt_"), TokenHash: auth.HashToken(tok), Description: "local agent (ctl-0)",
		CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour), SingleUse: true,
	})
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(tok+"\n"), 0o600)
}

// loadOrCreateToken reads a random secret from path, creating it (0600) once.
func loadOrCreateToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		return strings.TrimSpace(string(b)), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	tok := auth.NewToken("")
	return tok, os.WriteFile(path, []byte(tok+"\n"), 0o600)
}

// loopbackURLHost turns a listen address into something reachable from the
// host network namespace (":7070" or "0.0.0.0:7070" become "127.0.0.1:7070").
// regStorageIfMaint offers storage switching only with the registry system
// task (and so its maintenance), which switching relies on.
func regStorageIfMaint(m *regmaint.Manager, s *regstorage.Manager) *regstorage.Manager {
	if m == nil {
		return nil
	}
	return s
}

func loopbackURLHost(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}

// initBaseDomain stores the first base domain: --base-domain, or
// <address>.sslip.io (§5.0.2) — the public IP, or in dev mode the address
// the machine is reached at. An existing domain is never replaced, except
// that an sslip.io/nip.io one follows a changed address.
func initBaseDomain(ctx context.Context, cfg config.Controller, domains *domain.Service, det *domain.Detector, log *slog.Logger) error {
	address := func() (string, error) { // in dev mode, the local address (see the detector)
		dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return det.PublicIP(dctx)
	}
	if cur := domains.Base(); cur != "" {
		// After a restore on a new host, an sslip.io/nip.io domain still names the old IP.
		if svc, ok := domain.WildcardService(cur); ok {
			ip, err := address()
			if want := domain.Wildcard(ip, svc); err == nil && want != cur {
				log.Warn("public IP changed: moving the base domain", "from", cur, "to", want)
				_, err = domains.Set(ctx, want)
				return err
			}
		}
		return nil
	}
	base := cfg.BaseDomain
	if base == "off" { // no base domain: services on <name>.localhost over HTTP (tests)
		return nil
	}
	if base == "" {
		ip, err := address()
		if err != nil {
			log.Warn("no base domain: public IP detection failed; set one with --base-domain or in Settings → Domains", "err", err)
			return nil
		}
		base = domain.Wildcard(ip, "sslip.io")
	}
	if _, err := domains.Set(ctx, base); err != nil {
		return fmt.Errorf("--base-domain: %w", err)
	}
	log.Info("base domain set", "domain", base)
	return nil
}

// devAddress is where a development or test controller is reached: the
// agent advertise address when it is an IP, else this host's address on its
// default route, else loopback. sslip.io resolves private addresses too, so
// <address>.sslip.io names work from the same network.
func devAddress(cfg config.Controller) string {
	if host, _, err := net.SplitHostPort(cfg.AgentAdvertise); err == nil {
		if a, err := netip.ParseAddr(host); err == nil && a.Is4() && !a.IsUnspecified() && !a.IsLoopback() {
			return a.String()
		}
	}
	// A UDP "connection" sends nothing; it only picks the outgoing interface.
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		defer c.Close()
		if a, ok := c.LocalAddr().(*net.UDPAddr); ok && a.IP.To4() != nil && !a.IP.IsLoopback() {
			return a.IP.String()
		}
	}
	return "127.0.0.1"
}

// acmeHTTPClient trusts the system roots plus caFile, if given.
func acmeHTTPClient(caFile string) (*http.Client, error) {
	c := &http.Client{Timeout: 30 * time.Second}
	if caFile == "" {
		return c, nil
	}
	pemData, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("--acme-ca-file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pemData) {
		return nil, fmt.Errorf("--acme-ca-file: no certificates in %s", caFile)
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	c.Transport = t
	return c, nil
}

// agentHost is the name agents reach the gateway at through Traefik
// ("" without a base domain).
func agentHost(base string) string {
	if base == "" {
		return ""
	}
	return "agent." + base
}

func portOf(addr string) string {
	_, p, _ := net.SplitHostPort(addr)
	return p
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// devPort is the port to put in development URLs ("" for 80).
func devPort(p string) string {
	if p == "80" {
		return ""
	}
	return p
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// serveOnMesh also serves the API on the controller's private-network address
// (10.90.0.1), for Cloud Shell and other nodes, once the local agent has
// brought the mesh up. It is not needed when the API already listens on
// every address.
func serveOnMesh(ctx context.Context, listen string, srv *http.Server, log *slog.Logger) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || host == "" || host == "0.0.0.0" || host == "::" {
		return
	}
	addr := net.JoinHostPort(mesh.MeshAddr(1).String(), port)
	for {
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			log.Info("API listening on the private network", "addr", addr)
			go func() { <-ctx.Done(); ln.Close() }()
			_ = srv.Serve(ln)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// postgresImages is the release's PostgreSQL image per major version, with
// overrides from --postgres-image ("18=img,17=img").
func postgresImages(override string) (map[string]string, error) {
	images := maps.Clone(system.PostgresImages)
	for _, kv := range strings.Split(override, ",") {
		if kv = strings.TrimSpace(kv); kv == "" {
			continue
		}
		v, img, ok := strings.Cut(kv, "=")
		if _, known := images[v]; !ok || !known || img == "" {
			return nil, fmt.Errorf("--postgres-image: %q is not VERSION=IMAGE for a version of %s", kv, strings.Join(slices.Sorted(maps.Keys(images)), ", "))
		}
		images[v] = img
	}
	return images, nil
}

// mergeEntrypoints combines Traefik entrypoint maps.
// portRange parses "LOW-HIGH".
func portRange(s string) (int, int, bool) {
	a, b, ok := strings.Cut(strings.TrimSpace(s), "-")
	if !ok {
		return 0, 0, false
	}
	lo, err1 := strconv.Atoi(a)
	hi, err2 := strconv.Atoi(b)
	return lo, hi, err1 == nil && err2 == nil && lo >= 1024 && hi <= 65535 && lo <= hi
}

// backupConnection lets controller backups use a registered S3 connection,
// whose credentials are read at every run.
func backupConnection(m *s3.Manager) func(ctx context.Context, ref string) (backup.Creds, error) {
	return func(ctx context.Context, ref string) (backup.Creds, error) {
		e, err := m.Get(ctx, ref)
		if err != nil {
			return backup.Creds{}, err
		}
		c, err := m.Credentials(ctx, e.ID)
		if err != nil {
			return backup.Creds{}, err
		}
		return backup.Creds{ID: e.ID, Name: e.Name, URL: c.URL, Region: c.Region, AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, PathStyle: c.PathStyle}, nil
	}
}

// backupConnections lists the registered S3 connections with their keys.
func backupConnections(m *s3.Manager) func(ctx context.Context) ([]backup.Creds, error) {
	get := backupConnection(m)
	return func(ctx context.Context) ([]backup.Creds, error) {
		list, err := m.List(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]backup.Creds, 0, len(list))
		for _, e := range list {
			if c, err := get(ctx, e.ID); err == nil {
				out = append(out, c)
			}
		}
		return out, nil
	}
}

// followChallengeServerIP moves the challenge server's sslip.io zone when the
// controller's public address changes (every 10 minutes, and once at start).
// The domains' CNAMEs then need the new target, which their pages show.
func followChallengeServerIP(ctx context.Context, svc *dns.Service, det *domain.Detector, log *slog.Logger) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		if ip, err := det.PublicIP(ctx); err == nil {
			if moved, err := svc.FollowChallengeServerIP(ctx, ip); err != nil {
				log.Warn("challenge server: follow the public address", "err", err)
			} else if moved {
				log.Warn("challenge server moved to the new public address: update each domain's _acme-challenge CNAME (shown on its Challenge tab)", "ip", ip, "zone", svc.Builtin.Zone())
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// controllerEnvFile holds the controller's settings on the host (install.sh).
const controllerEnvFile = "/etc/syncloud/controller.env"
