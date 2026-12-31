// Package api is the public HTTP API; there are no UI-only routes.
package api

import (
	"cmp"
	"context"
	_ "embed"
	"io/fs"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/ridoysheikh/syncloud/internal/addresses"
	"github.com/ridoysheikh/syncloud/internal/alerts"
	"github.com/ridoysheikh/syncloud/internal/autoscale"
	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/branding"
	"github.com/ridoysheikh/syncloud/internal/builds"
	"github.com/ridoysheikh/syncloud/internal/certs"
	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/discovery"
	"github.com/ridoysheikh/syncloud/internal/dns"
	"github.com/ridoysheikh/syncloud/internal/domain"
	"github.com/ridoysheikh/syncloud/internal/dr"
	"github.com/ridoysheikh/syncloud/internal/edge"
	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/execrelay"
	"github.com/ridoysheikh/syncloud/internal/fwstats"
	"github.com/ridoysheikh/syncloud/internal/gitconn"
	"github.com/ridoysheikh/syncloud/internal/gitserver"
	"github.com/ridoysheikh/syncloud/internal/globaldns"
	"github.com/ridoysheikh/syncloud/internal/health"
	"github.com/ridoysheikh/syncloud/internal/hostfw"
	"github.com/ridoysheikh/syncloud/internal/ingress"
	"github.com/ridoysheikh/syncloud/internal/jobs"
	"github.com/ridoysheikh/syncloud/internal/lbprotect"
	"github.com/ridoysheikh/syncloud/internal/logs"
	"github.com/ridoysheikh/syncloud/internal/mesh"
	"github.com/ridoysheikh/syncloud/internal/metrics"
	"github.com/ridoysheikh/syncloud/internal/nodedocker"
	"github.com/ridoysheikh/syncloud/internal/nodepool"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/pki"
	"github.com/ridoysheikh/syncloud/internal/ports"
	"github.com/ridoysheikh/syncloud/internal/quota"
	"github.com/ridoysheikh/syncloud/internal/readiness"
	"github.com/ridoysheikh/syncloud/internal/registry"
	"github.com/ridoysheikh/syncloud/internal/regmaint"
	"github.com/ridoysheikh/syncloud/internal/regstorage"
	"github.com/ridoysheikh/syncloud/internal/s3"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/shell"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/system"
	"github.com/ridoysheikh/syncloud/internal/traefik"
	"github.com/ridoysheikh/syncloud/internal/upgrade"
	"github.com/ridoysheikh/syncloud/internal/upgrade/rollout"
	"github.com/ridoysheikh/syncloud/internal/upstream"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// OpenAPISpec is the API contract, served at /api/v1/openapi.json.
// A test keeps it in sync with Routes.
//
//go:embed openapi.json
var OpenAPISpec []byte

type Server struct {
	store                 *store.Store
	secrets               *secrets.Box
	ca                    *pki.CA
	nodes                 *nodes.Registry
	gatewayAddr           string
	gatewayEndpointsFn    func(string) []GatewayEndpoint
	system                *system.Manager
	registry              *registry.Issuer
	internal              map[string]http.Handler
	domains               *domain.Service
	detector              *domain.Detector
	certs                 *certs.Manager
	acme                  ACMEInfo
	onSetup               func()
	branding              *branding.Manager
	backups               *backup.Manager
	dr                    *dr.Manager
	recovery              Recovery
	mesh                  *mesh.Manager
	downloadsDir          string
	workloads             *workload.Manager
	databases             *dbs.Manager
	logs                  *logs.Store
	exec                  *execrelay.Relay
	nodeDocker            *nodedocker.Relay
	jobs                  *jobs.Manager
	health                *health.Monitor
	registryBrowser       *registry.Browser
	builds                *builds.Manager
	metrics               *metrics.Store
	regMaint              *regmaint.Manager
	regStorage            *regstorage.Manager
	upstreams             *upstream.Manager
	registryHosts         func() []string
	autoscaler            *autoscale.Manager
	alerts                *alerts.Manager
	heartbeat             Heartbeat
	readiness             func(context.Context) []readiness.Finding
	risks                 *readiness.Acceptances
	securityGroups        bool
	onSecurityChange      func()
	fwStats               *fwstats.Stats
	quotas                *quota.Manager
	shell                 *shell.Manager
	pools                 *nodepool.Manager
	floating              *addresses.Mover
	edges                 *edge.Manager
	ingress               *ingress.Manager
	hostFW                *hostfw.Manager
	ports                 *ports.Ledger
	dns                   *dns.Service
	exports               exportLimiter
	protection            *lbprotect.Manager
	upgrades              *upgrade.Service
	s3                    *s3.Manager
	agentRollout          *rollout.Manager
	discovery             *discovery.Manager
	traefik               *traefik.Provider
	traefikExtras         *traefik.Extras
	gitConns              *gitconn.Manager
	gitServer             *gitserver.Manager
	onTraefikSettings     func()
	controllerSchedulable bool
	leaderNode            string // the leading controller's server
	confirm               func(context.Context)
	control               Control
	globalDNS             *globaldns.Manager
	bus                   *events.Bus
	log                   *slog.Logger
	web                   fs.FS // built dashboard (may be empty in development)
	now                   func() time.Time
	startedAt             time.Time
	watchdogSeen          atomic.Int64 // unix time a watchdog last asked

	iamCache   stmtCache
	requireMFA atomic.Bool // every human must use MFA

	loginLimiter *attemptLimiter
	setupLimiter *attemptLimiter
	joinLimiter  *attemptLimiter
	// registryLimiter counts failed registry logins only: Docker asks for a
	// token per repository and action, so a CI pushing several images makes
	// many requests in a row.
	registryLimiter *attemptLimiter
	// pullOnly: this server answers for a standby and grants pulls only.
	pullOnly    bool
	moveLimiter *attemptLimiter
	mover       Mover

	// Agents over MCP.
	handler         http.Handler // the whole chain, for calls made for them
	clientDocs      *http.Client
	mcpLimiter      *attemptLimiter
	tokenLimiter    *attemptLimiter
	registerLimiter *attemptLimiter
}

type Options struct {
	Store   *store.Store
	Secrets *secrets.Box
	CA      *pki.CA
	Nodes   *nodes.Registry
	// GatewayAddr is the agent gateway address returned to joining nodes.
	GatewayAddr string
	// GatewayEndpoints lists the gateway addresses for a node, in order (nil: GatewayAddr only).
	GatewayEndpoints func(node string) []GatewayEndpoint
	// System reports platform components (system tasks); may be nil in tests.
	System *system.Manager
	// Registry issues Docker registry tokens; nil disables the token endpoint.
	Registry *registry.Issuer
	// Internal handlers are mounted as-is outside the public API (e.g. the
	// Traefik config endpoint) and carry their own authentication.
	Internal map[string]http.Handler
	// Domains, Detector and Certs back the domain settings; may be nil.
	Domains  *domain.Service
	Detector *domain.Detector
	Certs    *certs.Manager
	ACME     ACMEInfo
	// OnSetup runs after the root account is created.
	OnSetup func()
	// Backups manages S3 backups; may be nil.
	Backups *backup.Manager
	// DR reports what is backed up and what is at risk; may be nil.
	DR *dr.Manager
	// Recovery shows a recovery of this cluster; may be nil.
	Recovery Recovery
	// Mesh reports the private network; may be nil.
	Mesh *mesh.Manager
	// DownloadsDir holds agent/CLI binaries served at /downloads/ ("" disables).
	DownloadsDir string
	// Workloads runs services; may be nil.
	Workloads *workload.Manager
	// Databases runs managed Valkey; may be nil.
	Databases *dbs.Manager
	// Logs serves container logs; may be nil.
	Logs *logs.Store
	// Exec relays interactive commands to tasks; may be nil.
	Exec *execrelay.Relay
	// NodeDocker measures and cleans Docker on nodes; may be nil.
	NodeDocker *nodedocker.Relay
	// Jobs runs one-off, scheduled and hook jobs; may be nil.
	Jobs *jobs.Manager
	// Health is the central health monitor; may be nil.
	Health *health.Monitor
	// RegistryBrowser reads repositories and images; may be nil.
	RegistryBrowser *registry.Browser
	// Builds builds Git commits into images; may be nil.
	Builds *builds.Manager
	// Metrics reads task resource usage; may be nil.
	Metrics *metrics.Store
	// RegistryMaint applies lifecycle policies and runs GC; may be nil.
	RegistryMaint *regmaint.Manager
	// RegistryStorage switches the registry between disk and S3; may be nil.
	RegistryStorage *regstorage.Manager
	// Upstreams stores third-party registry credentials; may be nil.
	Upstreams *upstream.Manager
	// RegistryHosts are the names images use for the private registry.
	RegistryHosts func() []string
	// Autoscaler runs target tracking policies.
	Autoscaler *autoscale.Manager
	// Alerts evaluates alert rules and notifies channels.
	Alerts *alerts.Manager
	// SecurityGroups is on when containers are isolated;
	// OnSecurityChange republishes the compiled policy.
	SecurityGroups   bool
	OnSecurityChange func()
	FirewallStats    *fwstats.Stats
	Quotas           *quota.Manager
	Shell            *shell.Manager
	Pools            *nodepool.Manager
	FloatingIPs      *addresses.Mover
	Edges            *edge.Manager
	Ingress          *ingress.Manager
	HostFirewall     *hostfw.Manager
	Ports            *ports.Ledger
	// Move hands the cluster over to a new server; may be nil.
	Move Mover
	// DNS manages domains, DNS providers and records; may be nil.
	DNS            *dns.Service
	Protection     *lbprotect.Manager
	Upgrades       *upgrade.Service
	S3             *s3.Manager
	AgentRollout   *rollout.Manager
	Discovery      *discovery.Manager
	Traefik        *traefik.Provider
	TraefikExtras  *traefik.Extras
	GitConnections *gitconn.Manager
	GitServer      *gitserver.Manager
	// OnTraefikSettings re-renders the Traefik replicas after the static
	// settings changed.
	OnTraefikSettings func()
	// ControllerSchedulable lets ctl-0 run services from the moment it joins.
	ControllerSchedulable bool
	// ControllerNode is the leading controller's server ("": ctl-0).
	ControllerNode string
	// Confirm waits until a standby controller has what was just written
	// (nil: this is the only controller).
	Confirm func(context.Context)
	// Control runs the standby controllers (nil: none can be managed).
	Control Control
	// Heartbeat calls an address while the platform is healthy (nil: not available).
	Heartbeat Heartbeat
	// Readiness lists the cluster's weak points (nil: none).
	Readiness func(context.Context) []readiness.Finding
	// Risks keeps which of them were accepted (nil: none can be).
	Risks *readiness.Acceptances
	// GlobalDNS is the delegated subdomain (nil: not available).
	GlobalDNS *globaldns.Manager
	Bus       *events.Bus
	Log       *slog.Logger
	Web       fs.FS
	// Branding is the workspace name, title and logo; may be nil.
	Branding *branding.Manager
	// MCPClientDocs fetches MCP clients' metadata documents (nil: from the
	// internet only).
	MCPClientDocs *http.Client
	// Now is overridable for tests.
	Now func() time.Time
}

func New(o Options) *Server {
	if o.Now == nil {
		o.Now = time.Now
	}
	srv := &Server{
		store:                 o.Store,
		secrets:               o.Secrets,
		ca:                    o.CA,
		nodes:                 o.Nodes,
		gatewayAddr:           o.GatewayAddr,
		gatewayEndpointsFn:    o.GatewayEndpoints,
		system:                o.System,
		registry:              o.Registry,
		internal:              o.Internal,
		domains:               o.Domains,
		detector:              o.Detector,
		certs:                 o.Certs,
		acme:                  o.ACME,
		onSetup:               o.OnSetup,
		branding:              o.Branding,
		backups:               o.Backups,
		dr:                    o.DR,
		recovery:              o.Recovery,
		mesh:                  o.Mesh,
		downloadsDir:          o.DownloadsDir,
		workloads:             o.Workloads,
		databases:             o.Databases,
		logs:                  o.Logs,
		exec:                  o.Exec,
		nodeDocker:            o.NodeDocker,
		jobs:                  o.Jobs,
		health:                o.Health,
		registryBrowser:       o.RegistryBrowser,
		builds:                o.Builds,
		metrics:               o.Metrics,
		regMaint:              o.RegistryMaint,
		regStorage:            o.RegistryStorage,
		upstreams:             o.Upstreams,
		registryHosts:         o.RegistryHosts,
		autoscaler:            o.Autoscaler,
		alerts:                o.Alerts,
		heartbeat:             o.Heartbeat,
		readiness:             o.Readiness,
		risks:                 o.Risks,
		securityGroups:        o.SecurityGroups,
		onSecurityChange:      o.OnSecurityChange,
		fwStats:               o.FirewallStats,
		quotas:                o.Quotas,
		shell:                 o.Shell,
		pools:                 o.Pools,
		floating:              o.FloatingIPs,
		edges:                 o.Edges,
		ingress:               o.Ingress,
		hostFW:                o.HostFirewall,
		ports:                 o.Ports,
		dns:                   o.DNS,
		mover:                 o.Move,
		protection:            o.Protection,
		upgrades:              o.Upgrades,
		s3:                    o.S3,
		startedAt:             time.Now(),
		agentRollout:          o.AgentRollout,
		discovery:             o.Discovery,
		traefik:               o.Traefik,
		traefikExtras:         o.TraefikExtras,
		gitConns:              o.GitConnections,
		gitServer:             o.GitServer,
		onTraefikSettings:     o.OnTraefikSettings,
		controllerSchedulable: o.ControllerSchedulable,
		leaderNode:            cmp.Or(o.ControllerNode, controllerNode),
		confirm:               o.Confirm,
		control:               cmp.Or[Control](o.Control, noControl{}),
		globalDNS:             o.GlobalDNS,
		bus:                   o.Bus,
		log:                   o.Log,
		web:                   o.Web,
		now:                   o.Now,
		loginLimiter:          newAttemptLimiter(10, 5*time.Minute),
		setupLimiter:          newAttemptLimiter(10, 5*time.Minute),
		joinLimiter:           newAttemptLimiter(20, 5*time.Minute),
		registryLimiter:       newAttemptLimiter(100, 5*time.Minute),
		moveLimiter:           newAttemptLimiter(20, 5*time.Minute),
		clientDocs:            cmp.Or(o.MCPClientDocs, publicHTTPClient()),
		mcpLimiter:            newAttemptLimiter(300, time.Minute),
		tokenLimiter:          newAttemptLimiter(20, 5*time.Minute),
		registerLimiter:       newAttemptLimiter(20, time.Hour),
	}
	if o.Store != nil {
		v, _, _ := o.Store.GetSetting(context.Background(), SettingRequireMFA)
		srv.requireMFA.Store(v != "0") // on until someone turns it off
	}
	return srv

}

// Route is one API endpoint. Path uses OpenAPI-style {param} placeholders,
// which net/http's ServeMux also understands.
type Route struct {
	Method string
	Path   string
	Public bool // no authentication required
	h      http.HandlerFunc
}

// Routes returns every API endpoint.
func (s *Server) Routes() []Route {
	return []Route{
		{Method: "GET", Path: "/api/v1/system/status", Public: true, h: s.handleStatus},
		{Method: "GET", Path: "/api/v1/branding", Public: true, h: s.handleGetBranding},
		{Method: "PUT", Path: "/api/v1/branding", h: s.handleSetBranding},
		{Method: "PUT", Path: "/api/v1/branding/logo", h: s.handleSetBrandingLogo},
		{Method: "DELETE", Path: "/api/v1/branding/logo", h: s.handleDeleteBrandingLogo},
		{Method: "GET", Path: "/api/v1/openapi.json", Public: true, h: handleOpenAPI},
		{Method: "GET", Path: "/api/v1/system/tasks", h: s.handleSystemTasks},
		{Method: "GET", Path: "/api/v1/registry/token", Public: true, h: s.handleRegistryToken},
		{Method: "GET", Path: "/api/v1/registry/info", h: s.handleRegistryInfo},
		{Method: "GET", Path: "/api/v1/registry/repositories", h: s.handleListRepositories},
		{Method: "DELETE", Path: "/api/v1/registry/repositories", h: s.handleDeleteRepository},
		{Method: "GET", Path: "/api/v1/registry/images", h: s.handleListImages},
		{Method: "DELETE", Path: "/api/v1/registry/images", h: s.handleDeleteImage},
		{Method: "GET", Path: "/api/v1/registry/images/details", h: s.handleInspectImage},
		{Method: "POST", Path: "/api/v1/registry/images/tag", h: s.handleTagImage},
		{Method: "GET", Path: "/api/v1/registry/usage", h: s.handleRegistryUsage},
		{Method: "GET", Path: "/api/v1/registry/lifecycle", h: s.handleGetLifecycle},
		{Method: "PUT", Path: "/api/v1/registry/lifecycle", h: s.handlePutLifecycle},
		{Method: "DELETE", Path: "/api/v1/registry/lifecycle", h: s.handleDeleteLifecycle},
		{Method: "POST", Path: "/api/v1/registry/lifecycle/preview", h: s.handlePreviewLifecycle},
		{Method: "GET", Path: "/api/v1/registry/gc", h: s.handleGCRuns},
		{Method: "GET", Path: "/api/v1/registry/events", h: s.handleRegistryEvents},
		{Method: "GET", Path: "/api/v1/registry/upstreams", h: s.handleListUpstreams},
		{Method: "PUT", Path: "/api/v1/registry/upstreams", h: s.handlePutUpstream},
		{Method: "DELETE", Path: "/api/v1/registry/upstreams/{id}", h: s.handleDeleteUpstream},
		{Method: "POST", Path: "/api/v1/registry/gc", h: s.handleStartGC},
		{Method: "GET", Path: "/api/v1/registry/storage", h: s.handleGetRegistryStorage},
		{Method: "PUT", Path: "/api/v1/registry/storage", h: s.handleSetRegistryStorage},
		{Method: "POST", Path: "/api/v1/setup", Public: true, h: s.handleSetup},
		{Method: "POST", Path: "/api/v1/auth/login", Public: true, h: s.handleLogin},
		{Method: "POST", Path: "/api/v1/auth/logout", h: s.handleLogout},
		{Method: "GET", Path: "/api/v1/auth/me", h: s.handleMe},
		{Method: "GET", Path: "/api/v1/stream", h: s.handleStream},
		{Method: "GET", Path: "/api/v1/mcp/authorize", h: s.handleGetMCPAuthorization},
		{Method: "POST", Path: "/api/v1/mcp/authorize", h: s.handleApproveMCPAuthorization},
		{Method: "GET", Path: "/api/v1/mcp/connections", h: s.handleListMCPConnections},
		{Method: "DELETE", Path: "/api/v1/mcp/connections/{id}", h: s.handleRevokeMCPConnection},
		{Method: "DELETE", Path: "/api/v1/mcp/connections/{id}/window", h: s.handleEndMCPWindow},
		{Method: "GET", Path: "/api/v1/mcp/requests", h: s.handleListMCPRequests},
		{Method: "GET", Path: "/api/v1/mcp/requests/{id}", h: s.handleGetMCPRequest},
		{Method: "POST", Path: "/api/v1/mcp/requests/{id}/approve", h: s.handleApproveMCPRequest},
		{Method: "POST", Path: "/api/v1/mcp/requests/{id}/deny", h: s.handleDenyMCPRequest},
		{Method: "GET", Path: "/api/v1/iam/access-keys", h: s.handleListAccessKeys},
		{Method: "POST", Path: "/api/v1/iam/access-keys", h: s.handleCreateAccessKey},
		{Method: "DELETE", Path: "/api/v1/iam/access-keys/{id}", h: s.handleDeleteAccessKey},
		{Method: "GET", Path: "/api/v1/iam/tokens", h: s.handleListTokens},
		{Method: "POST", Path: "/api/v1/iam/tokens", h: s.handleCreateToken},
		{Method: "DELETE", Path: "/api/v1/iam/tokens/{id}", h: s.handleDeleteToken},
		{Method: "GET", Path: "/api/v1/iam/users", h: s.handleListUsers},
		{Method: "POST", Path: "/api/v1/iam/users", h: s.handleCreateUser},
		{Method: "PUT", Path: "/api/v1/iam/users/{id}", h: s.handleUpdateUser},
		{Method: "DELETE", Path: "/api/v1/iam/users/{id}", h: s.handleDeleteUser},
		{Method: "GET", Path: "/api/v1/iam/groups", h: s.handleListGroups},
		{Method: "POST", Path: "/api/v1/iam/groups", h: s.handleCreateGroup},
		{Method: "PUT", Path: "/api/v1/iam/groups/{id}", h: s.handleUpdateGroup},
		{Method: "DELETE", Path: "/api/v1/iam/groups/{id}", h: s.handleDeleteGroup},
		{Method: "GET", Path: "/api/v1/iam/policies", h: s.handleListPolicies},
		{Method: "POST", Path: "/api/v1/iam/policies", h: s.handleCreatePolicy},
		{Method: "PUT", Path: "/api/v1/iam/policies/{id}", h: s.handleUpdatePolicy},
		{Method: "DELETE", Path: "/api/v1/iam/policies/{id}", h: s.handleDeletePolicy},
		{Method: "GET", Path: "/api/v1/iam/attachments", h: s.handleListAttachments},
		{Method: "POST", Path: "/api/v1/iam/attachments", h: s.handleAttachPolicy},
		{Method: "DELETE", Path: "/api/v1/iam/attachments", h: s.handleDetachPolicy},
		{Method: "GET", Path: "/api/v1/iam/roles", h: s.handleListRoles},
		{Method: "POST", Path: "/api/v1/iam/roles", h: s.handleCreateRole},
		{Method: "PUT", Path: "/api/v1/iam/roles/{id}", h: s.handleUpdateRole},
		{Method: "DELETE", Path: "/api/v1/iam/roles/{id}", h: s.handleDeleteRole},
		{Method: "POST", Path: "/api/v1/iam/mfa", h: s.handleBeginMFA},
		{Method: "POST", Path: "/api/v1/iam/mfa/enable", h: s.handleEnableMFA},
		{Method: "DELETE", Path: "/api/v1/iam/mfa", h: s.handleDisableMFA},
		{Method: "POST", Path: "/api/v1/iam/password", h: s.handleChangePassword},
		{Method: "GET", Path: "/api/v1/iam/settings", h: s.handleGetIAMSettings},
		{Method: "PUT", Path: "/api/v1/iam/settings", h: s.handlePutIAMSettings},
		{Method: "POST", Path: "/api/v1/iam/simulate", h: s.handleSimulate},
		{Method: "GET", Path: "/api/v1/iam/actions", h: s.handleListActions},
		{Method: "GET", Path: "/api/v1/iam/me/permissions", h: s.handleMyPermissions},
		{Method: "POST", Path: "/api/v1/sts/assume-role", h: s.handleAssumeRole},
		{Method: "GET", Path: "/api/v1/audit", h: s.handleListAudit},
		{Method: "GET", Path: "/api/v1/quotas", h: s.handleListQuotas},
		{Method: "GET", Path: "/api/v1/cloud-providers", h: s.handleListProviders},
		{Method: "POST", Path: "/api/v1/cloud-providers", h: s.handleCreateProvider},
		{Method: "DELETE", Path: "/api/v1/cloud-providers/{id}", h: s.handleDeleteProvider},
		{Method: "GET", Path: "/api/v1/cloud-providers/{id}/addresses", h: s.handleListProviderAddresses},
		{Method: "GET", Path: "/api/v1/cloud-providers/{id}/load-balancers", h: s.handleListProviderLoadBalancers},
		{Method: "GET", Path: "/api/v1/provider-balancers", h: s.handleListProviderBalancers},
		{Method: "POST", Path: "/api/v1/provider-balancers", h: s.handleLinkProviderBalancer},
		{Method: "DELETE", Path: "/api/v1/provider-balancers/{id}", h: s.handleUnlinkProviderBalancer},
		{Method: "GET", Path: "/api/v1/floating-ips", h: s.handleListFloatingIPs},
		{Method: "POST", Path: "/api/v1/floating-ips", h: s.handleLinkFloatingIP},
		{Method: "DELETE", Path: "/api/v1/floating-ips/{id}", h: s.handleUnlinkFloatingIP},
		{Method: "GET", Path: "/api/v1/node-pools", h: s.handleListNodePools},
		{Method: "POST", Path: "/api/v1/node-pools", h: s.handleCreateNodePool},
		{Method: "PUT", Path: "/api/v1/node-pools/{pool}", h: s.handleUpdateNodePool},
		{Method: "DELETE", Path: "/api/v1/node-pools/{pool}", h: s.handleDeleteNodePool},
		{Method: "GET", Path: "/api/v1/node-pools/{pool}/events", h: s.handleNodePoolEvents},
		{Method: "POST", Path: "/api/v1/node-pools/{pool}/join-command", h: s.handlePoolJoinCommand},
		{Method: "PUT", Path: "/api/v1/nodes/{id}/pool", h: s.handleSetNodePool},
		{Method: "POST", Path: "/api/v1/nodes/{id}/rejoin-token", h: s.handleRejoinToken},
		{Method: "GET", Path: "/api/v1/edges", h: s.handleListEdges},
		{Method: "GET", Path: "/api/v1/system/health", Public: true, h: s.handleHealth},
		{Method: "GET", Path: "/api/v1/metrics/query", h: s.handleExploreMetrics},
		{Method: "GET", Path: "/api/v1/metrics/names", h: s.handleMetricNames},
		{Method: "GET", Path: "/api/v1/metrics/overview", h: s.handleOverviewMetrics},
		{Method: "GET", Path: "/api/v1/s3/endpoints", h: s.handleListS3Endpoints},
		{Method: "POST", Path: "/api/v1/s3/endpoints", h: s.handleCreateS3Endpoint},
		{Method: "GET", Path: "/api/v1/s3/endpoints/{endpoint}", h: s.handleGetS3Endpoint},
		{Method: "PUT", Path: "/api/v1/s3/endpoints/{endpoint}", h: s.handleUpdateS3Endpoint},
		{Method: "DELETE", Path: "/api/v1/s3/endpoints/{endpoint}", h: s.handleDeleteS3Endpoint},
		{Method: "GET", Path: "/api/v1/s3/endpoints/{endpoint}/buckets", h: s.handleListS3Buckets},
		{Method: "POST", Path: "/api/v1/s3/endpoints/{endpoint}/buckets", h: s.handleCreateS3Bucket},
		{Method: "GET", Path: "/api/v1/s3/endpoints/{endpoint}/buckets/{bucket}/objects", h: s.handleListS3Objects},
		{Method: "GET", Path: "/api/v1/s3/endpoints/{endpoint}/buckets/{bucket}/usage", h: s.handleGetS3Usage},
		{Method: "GET", Path: "/api/v1/s3/endpoints/{endpoint}/buckets/{bucket}/object", h: s.handleDownloadS3Object},
		{Method: "PUT", Path: "/api/v1/s3/endpoints/{endpoint}/buckets/{bucket}/object", h: s.handleUploadS3Object},
		{Method: "DELETE", Path: "/api/v1/s3/endpoints/{endpoint}/buckets/{bucket}/object", h: s.handleDeleteS3Object},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/s3", h: s.handleGetServiceS3},
		{Method: "PUT", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/s3", h: s.handleSetServiceS3},
		{Method: "GET", Path: "/api/v1/system/upgrade", h: s.handleGetUpgrade},
		{Method: "POST", Path: "/api/v1/system/upgrade", h: s.handleStartUpgrade},
		{Method: "GET", Path: "/api/v1/nodes/agent-upgrade", h: s.handleGetAgentUpgrade},
		{Method: "POST", Path: "/api/v1/nodes/agent-upgrade", h: s.handleStartAgentUpgrade},
		{Method: "GET", Path: "/api/v1/docs/cli", h: s.handleListCommands},
		{Method: "POST", Path: "/api/v1/shell", h: s.handleStartShell},
		{Method: "GET", Path: "/api/v1/shell", h: s.handleGetShell},
		{Method: "DELETE", Path: "/api/v1/shell", h: s.handleStopShell},
		{Method: "GET", Path: "/api/v1/shell/exec", h: s.handleExecShell},
		{Method: "GET", Path: "/api/v1/projects/{project}/quota", h: s.handleGetQuota},
		{Method: "PUT", Path: "/api/v1/projects/{project}/quota", h: s.handlePutQuota},
		{Method: "DELETE", Path: "/api/v1/projects/{project}/quota", h: s.handleDeleteQuota},
		{Method: "PUT", Path: "/api/v1/projects/{project}/environments/{env}/quota", h: s.handlePutEnvironmentQuota},
		{Method: "DELETE", Path: "/api/v1/projects/{project}/environments/{env}/quota", h: s.handleDeleteQuota},
		{Method: "GET", Path: "/api/v1/usage", h: s.handleGetUsage},
		{Method: "GET", Path: "/api/v1/usage/projects", h: s.handleProjectUsage},
		{Method: "GET", Path: "/api/v1/usage/export", h: s.handleExportUsage},
		{Method: "GET", Path: "/api/v1/audit/export", h: s.handleExportAudit},
		{Method: "POST", Path: "/api/v1/auth/device", Public: true, h: s.handleStartDevice},
		{Method: "POST", Path: "/api/v1/auth/device/token", Public: true, h: s.handleDeviceToken},
		{Method: "POST", Path: "/api/v1/auth/device/approve", h: s.handleApproveDevice},
		{Method: "POST", Path: "/api/v1/nodes/join", Public: true, h: s.handleJoin},
		{Method: "GET", Path: "/api/v1/nodes", h: s.handleListNodes},
		{Method: "DELETE", Path: "/api/v1/nodes/{id}", h: s.handleDeleteNode},
		{Method: "GET", Path: "/api/v1/nodes/{id}/metrics", h: s.handleNodeMetrics},
		{Method: "GET", Path: "/api/v1/nodes/{id}/shell", h: s.handleNodeShell},
		{Method: "GET", Path: "/api/v1/nodes/{id}/docker", h: s.handleNodeDocker},
		{Method: "POST", Path: "/api/v1/nodes/{id}/docker/clean", h: s.handleCleanNodeDocker},
		{Method: "GET", Path: "/api/v1/nodes/join-tokens", h: s.handleListJoinTokens},
		{Method: "POST", Path: "/api/v1/nodes/join-tokens", h: s.handleCreateJoinToken},
		{Method: "DELETE", Path: "/api/v1/nodes/join-tokens/{id}", h: s.handleDeleteJoinToken},
		{Method: "GET", Path: "/api/v1/settings/domain", h: s.handleGetDomain},
		{Method: "PUT", Path: "/api/v1/settings/domain", h: s.handleSetDomain},
		{Method: "GET", Path: "/api/v1/certificates", h: s.handleListCertificates},
		{Method: "POST", Path: "/api/v1/certificates/{host}/renew", h: s.handleRenewCertificate},
		{Method: "GET", Path: "/api/v1/backups/config", h: s.handleGetBackupConfig},
		{Method: "PUT", Path: "/api/v1/backups/config", h: s.handleSetBackupConfig},
		{Method: "DELETE", Path: "/api/v1/backups/config", h: s.handleDeleteBackupConfig},
		{Method: "GET", Path: "/api/v1/backups", h: s.handleListBackups},
		{Method: "POST", Path: "/api/v1/backups", h: s.handleRunBackup},
		{Method: "GET", Path: "/api/v1/backups/download", h: s.handleDownloadBackup},
		{Method: "GET", Path: "/api/v1/backups/protection", h: s.handleGetDataProtection},
		{Method: "GET", Path: "/api/v1/global-dns", h: s.handleGetGlobalDNS},
		{Method: "PUT", Path: "/api/v1/global-dns", h: s.handleSetGlobalDNS},
		{Method: "DELETE", Path: "/api/v1/global-dns", h: s.handleDeleteGlobalDNS},
		{Method: "POST", Path: "/api/v1/global-dns/check", h: s.handleCheckGlobalDNS},
		{Method: "GET", Path: "/api/v1/controllers", h: s.handleListControllers},
		{Method: "POST", Path: "/api/v1/controllers", h: s.handleAddController},
		{Method: "DELETE", Path: "/api/v1/controllers/{node}", h: s.handleRemoveController},
		{Method: "POST", Path: "/api/v1/controllers/{node}/hand-over", h: s.handleHandOverController},
		{Method: "GET", Path: "/api/v1/cluster-move", h: s.handleGetMove},
		{Method: "POST", Path: "/api/v1/cluster-move", h: s.handleStartMove},
		{Method: "DELETE", Path: "/api/v1/cluster-move", h: s.handleCancelMove},
		{Method: "GET", Path: "/api/v1/cluster-move/handover", Public: true, h: s.handover(s.handleGetMoveHandover)},
		{Method: "GET", Path: "/api/v1/cluster-move/handover/backup", Public: true, h: s.handover(s.handleGetMoveHandoverBackup)},
		{Method: "POST", Path: "/api/v1/cluster-move/handover/copy", Public: true, h: s.handover(s.handleCopyMoveHandover)},
		{Method: "POST", Path: "/api/v1/cluster-move/handover/prepare", Public: true, h: s.handover(s.handlePrepareMoveHandover)},
		{Method: "POST", Path: "/api/v1/cluster-move/handover/commit", Public: true, h: s.handover(s.handleCommitMoveHandover)},
		{Method: "POST", Path: "/api/v1/cluster-move/handover/report", Public: true, h: s.handover(s.handleReportMoveHandover)},
		{Method: "GET", Path: "/api/v1/cluster-restore", h: s.handleGetRecovery},
		{Method: "POST", Path: "/api/v1/cluster-restore/items/{id}/retry", h: s.handleRetryRecoveryItem},
		{Method: "GET", Path: "/api/v1/backups/kept", h: s.handleListKeptBackups},
		{Method: "GET", Path: "/api/v1/databases/{database}/snapshots", h: s.handleListDatabaseSnapshots},
		{Method: "POST", Path: "/api/v1/databases/{database}/snapshots", h: s.handleCreateDatabaseSnapshot},
		{Method: "DELETE", Path: "/api/v1/backups/kept/{id}", h: s.handlePurgeKeptBackup},
		{Method: "GET", Path: "/api/v1/network/mesh", h: s.handleMesh},
		{Method: "PUT", Path: "/api/v1/nodes/{id}/schedulable", h: s.handleSetSchedulable},
		{Method: "PUT", Path: "/api/v1/nodes/{id}/labels", h: s.handleSetNodeLabels},
		{Method: "GET", Path: "/api/v1/nodes/place-suggestions", h: s.handlePlaceSuggestions},
		{Method: "POST", Path: "/api/v1/nodes/{id}/drain", h: s.handleDrainNode},
		{Method: "GET", Path: "/api/v1/projects", h: s.handleListProjects},
		{Method: "POST", Path: "/api/v1/projects", h: s.handleCreateProject},
		{Method: "DELETE", Path: "/api/v1/projects/{project}", h: s.handleDeleteProject},
		{Method: "PUT", Path: "/api/v1/projects/{project}/nodes", h: s.handleSetProjectNodes},
		{Method: "GET", Path: "/api/v1/projects/{project}/ingress", h: s.handleGetProjectIngress},
		{Method: "PUT", Path: "/api/v1/projects/{project}/ingress", h: s.handleSetProjectIngress},
		{Method: "POST", Path: "/api/v1/projects/{project}/ingress/cut-over", h: s.handleCutOverProjectIngress},
		{Method: "GET", Path: "/api/v1/projects/{project}/protection", h: s.handleGetProjectProtection},
		{Method: "PUT", Path: "/api/v1/projects/{project}/protection", h: s.handleSetProjectProtection},
		{Method: "POST", Path: "/api/v1/projects/{project}/protection/valkey", h: s.handleCreateProtectionValkey},
		{Method: "GET", Path: "/api/v1/databases", h: s.handleListAllDatabases},
		{Method: "POST", Path: "/api/v1/databases", h: s.handleCreateDatabase},
		{Method: "GET", Path: "/api/v1/databases/engines", h: s.handleListDatabaseEngines},
		{Method: "POST", Path: "/api/v1/databases/pg-archive", h: s.handleInspectPgArchive},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/databases", h: s.handleListDatabases},
		{Method: "GET", Path: "/api/v1/databases/{database}", h: s.handleGetDatabase},
		{Method: "PUT", Path: "/api/v1/databases/{database}", h: s.handleUpdateDatabase},
		{Method: "DELETE", Path: "/api/v1/databases/{database}", h: s.handleDeleteDatabase},
		{Method: "PUT", Path: "/api/v1/databases/{database}/network", h: s.handleSetDatabaseNetwork},
		{Method: "GET", Path: "/api/v1/databases/{database}/credentials", h: s.handleDatabaseCredentials},
		{Method: "POST", Path: "/api/v1/databases/{database}/failover", h: s.handleFailoverDatabase},
		{Method: "POST", Path: "/api/v1/databases/{database}/members/{member}/replace", h: s.handleReplaceDatabaseMember},
		{Method: "GET", Path: "/api/v1/databases/{database}/metrics", h: s.handleDatabaseMetrics},
		{Method: "GET", Path: "/api/v1/databases/{database}/events", h: s.handleDatabaseEvents},
		{Method: "GET", Path: "/api/v1/databases/{database}/keys", h: s.handleScanDatabaseKeys},
		{Method: "GET", Path: "/api/v1/databases/{database}/key", h: s.handleGetDatabaseKey},
		{Method: "PUT", Path: "/api/v1/databases/{database}/key", h: s.handleSetDatabaseKey},
		{Method: "DELETE", Path: "/api/v1/databases/{database}/key", h: s.handleDeleteDatabaseKey},
		{Method: "PUT", Path: "/api/v1/databases/{database}/key/ttl", h: s.handleExpireDatabaseKey},
		{Method: "POST", Path: "/api/v1/databases/{database}/command", h: s.handleDatabaseCommand},
		{Method: "GET", Path: "/api/v1/databases/{database}/info", h: s.handleDatabaseInfo},
		{Method: "GET", Path: "/api/v1/databases/{database}/slowlog", h: s.handleDatabaseSlowlog},
		{Method: "GET", Path: "/api/v1/databases/{database}/backups", h: s.handleListDatabaseBackups},
		{Method: "POST", Path: "/api/v1/databases/{database}/backups", h: s.handleStartDatabaseBackup},
		{Method: "GET", Path: "/api/v1/databases/{database}/pg/databases", h: s.handleListPgDatabases},
		{Method: "POST", Path: "/api/v1/databases/{database}/pg/databases", h: s.handleCreatePgDatabase},
		{Method: "PUT", Path: "/api/v1/databases/{database}/pg/databases/{db}", h: s.handleAlterPgDatabase},
		{Method: "DELETE", Path: "/api/v1/databases/{database}/pg/databases/{db}", h: s.handleDropPgDatabase},
		{Method: "GET", Path: "/api/v1/databases/{database}/pg/roles", h: s.handleListPgRoles},
		{Method: "POST", Path: "/api/v1/databases/{database}/pg/roles", h: s.handleCreatePgRole},
		{Method: "GET", Path: "/api/v1/databases/{database}/pg/roles/{role}", h: s.handleGetPgRole},
		{Method: "PUT", Path: "/api/v1/databases/{database}/pg/roles/{role}", h: s.handleAlterPgRole},
		{Method: "DELETE", Path: "/api/v1/databases/{database}/pg/roles/{role}", h: s.handleDropPgRole},
		{Method: "GET", Path: "/api/v1/databases/{database}/pg/schema", h: s.handleGetPgSchema},
		{Method: "GET", Path: "/api/v1/databases/{database}/pg/object", h: s.handleGetPgObject},
		{Method: "POST", Path: "/api/v1/databases/{database}/pg/rows", h: s.handleReadPgRows},
		{Method: "GET", Path: "/api/v1/databases/{database}/pg/privileges", h: s.handleGetPgPrivileges},
		{Method: "POST", Path: "/api/v1/databases/{database}/pg/privileges", h: s.handleChangePgPrivileges},
		{Method: "GET", Path: "/api/v1/databases/{database}/pg/extensions", h: s.handleListPgExtensions},
		{Method: "POST", Path: "/api/v1/databases/{database}/pg/extensions", h: s.handleChangePgExtension},
		{Method: "POST", Path: "/api/v1/databases/{database}/pg/query", h: s.handleRunPgQuery},
		{Method: "POST", Path: "/api/v1/databases/{database}/pg/execute", h: s.handleExecutePgQuery},
		{Method: "GET", Path: "/api/v1/databases/{database}/pg/sessions", h: s.handleListPgSessions},
		{Method: "GET", Path: "/api/v1/databases/{database}/pg/settings", h: s.handleListPgSettings},
		{Method: "GET", Path: "/api/v1/databases/{database}/pg/replication", h: s.handleGetPgReplication},
		{Method: "POST", Path: "/api/v1/databases/{database}/pg/sessions/{pid}/cancel", h: s.handleCancelPgSession},
		{Method: "POST", Path: "/api/v1/databases/{database}/pg/sessions/{pid}/terminate", h: s.handleTerminatePgSession},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments", h: s.handleListEnvironments},
		{Method: "POST", Path: "/api/v1/projects/{project}/environments", h: s.handleCreateEnvironment},
		{Method: "DELETE", Path: "/api/v1/projects/{project}/environments/{env}", h: s.handleDeleteEnvironment},
		{Method: "PUT", Path: "/api/v1/projects/{project}/environments/{env}/policy", h: s.handleSetEnvironmentPolicy},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/variables", h: s.handleGetSharedEnv},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/metrics", h: s.handleEnvironmentMetrics},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/metrics", h: s.handleServiceMetrics},
		{Method: "PUT", Path: "/api/v1/projects/{project}/environments/{env}/variables", h: s.handleSetSharedEnv},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services", h: s.handleListServices},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}", h: s.handleGetService},
		{Method: "PUT", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}", h: s.handleApplyService},
		{Method: "DELETE", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}", h: s.handleDeleteService},
		{Method: "POST", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/scale", h: s.handleScaleService},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/autoscaling", h: s.handleGetAutoscaling},
		{Method: "PUT", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/autoscaling", h: s.handlePutAutoscaling},
		{Method: "DELETE", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/autoscaling", h: s.handleDeleteAutoscaling},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/autoscaling/charts", h: s.handleScalingCharts},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/scaling-events", h: s.handleScalingEvents},
		{Method: "POST", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/rollback", h: s.handleRollbackService},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/tasks", h: s.handleServiceTasks},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/revisions", h: s.handleServiceRevisions},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/deployments", h: s.handleServiceDeployments},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/deployments/{id}", h: s.handleGetDeployment},
		{Method: "POST", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/deployments/{id}/cancel", h: s.handleCancelDeployment},
		{Method: "POST", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/redeploy", h: s.handleRedeployService},
		{Method: "GET", Path: "/api/v1/projects/{project}/deployments", h: s.handleProjectDeployments},
		{Method: "PUT", Path: "/api/v1/projects/{project}", h: s.handleUpdateProject},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/domains", h: s.handleListServiceDomains},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/routing", h: s.handleGetRouting},
		{Method: "PUT", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/routing", h: s.handleSetRouting},
		{Method: "GET", Path: "/api/v1/projects/{project}/addresses", h: s.handleProjectAddresses},
		{Method: "GET", Path: "/api/v1/projects/{project}/ports/check", h: s.handleCheckProjectPublicPort},
		{Method: "GET", Path: "/api/v1/ports", h: s.handleListPublicPorts},
		{Method: "POST", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/domains", h: s.handleAddServiceDomain},
		{Method: "DELETE", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/domains/{host}", h: s.handleRemoveServiceDomain},
		{Method: "GET", Path: "/api/v1/domains/check", h: s.handleCheckDomain},
		{Method: "POST", Path: "/api/v1/certificates", h: s.handleRequestCertificate},
		{Method: "POST", Path: "/api/v1/certificates/import", h: s.handleImportCertificate},
		{Method: "GET", Path: "/api/v1/certificates/{id}", h: s.handleGetCertificate},
		{Method: "PUT", Path: "/api/v1/certificates/{id}", h: s.handleUpdateCertificate},
		{Method: "DELETE", Path: "/api/v1/certificates/{id}", h: s.handleDeleteCertificate},
		{Method: "POST", Path: "/api/v1/certificates/{id}/verify", h: s.handleVerifyCertificate},
		{Method: "POST", Path: "/api/v1/certificates/{id}/reissue", h: s.handleReissueCertificate},
		{Method: "POST", Path: "/api/v1/certificates/{id}/revoke", h: s.handleRevokeCertificate},
		{Method: "GET", Path: "/api/v1/certificates/{id}/chain", h: s.handleGetCertificateChain},
		{Method: "GET", Path: "/api/v1/certificates/{id}/events", h: s.handleListCertificateEvents},
		{Method: "GET", Path: "/api/v1/certificates/{id}/bundle", h: s.handleExportCertificate},
		{Method: "GET", Path: "/api/v1/certificate-requests", h: s.handleListCertificateRequests},
		{Method: "POST", Path: "/api/v1/certificate-requests", h: s.handleCreateCertificateRequest},
		{Method: "POST", Path: "/api/v1/certificate-requests/{id}/complete", h: s.handleCompleteCertificateRequest},
		{Method: "DELETE", Path: "/api/v1/certificate-requests/{id}", h: s.handleDeleteCertificateRequest},
		{Method: "GET", Path: "/api/v1/certificate-authorities", h: s.handleListCertificateAuthorities},
		{Method: "POST", Path: "/api/v1/certificate-authorities", h: s.handleCreateCertificateAuthority},
		{Method: "GET", Path: "/api/v1/certificate-authorities/{id}", h: s.handleGetCertificateAuthority},
		{Method: "PUT", Path: "/api/v1/certificate-authorities/{id}", h: s.handleUpdateCertificateAuthority},
		{Method: "DELETE", Path: "/api/v1/certificate-authorities/{id}", h: s.handleDeleteCertificateAuthority},
		{Method: "POST", Path: "/api/v1/certificate-authorities/{id}/test", h: s.handleTestCertificateAuthority},
		{Method: "GET", Path: "/api/v1/dns/providers", h: s.handleListDnsProviders},
		{Method: "POST", Path: "/api/v1/dns/providers", h: s.handleCreateDnsProvider},
		{Method: "GET", Path: "/api/v1/dns/providers/{id}", h: s.handleGetDnsProvider},
		{Method: "PUT", Path: "/api/v1/dns/providers/{id}", h: s.handleUpdateDnsProvider},
		{Method: "DELETE", Path: "/api/v1/dns/providers/{id}", h: s.handleDeleteDnsProvider},
		{Method: "POST", Path: "/api/v1/dns/providers/{id}/sync", h: s.handleSyncDnsProvider},
		{Method: "GET", Path: "/api/v1/dns/providers/{id}/zones", h: s.handleListDnsProviderZones},
		{Method: "GET", Path: "/api/v1/dns/lookup", h: s.handleQueryDns},
		{Method: "GET", Path: "/api/v1/domains", h: s.handleListDomains},
		{Method: "POST", Path: "/api/v1/domains", h: s.handleAddDomain},
		{Method: "GET", Path: "/api/v1/domains/{zone}", h: s.handleGetDomain2},
		{Method: "PUT", Path: "/api/v1/domains/{zone}", h: s.handleUpdateDomain},
		{Method: "DELETE", Path: "/api/v1/domains/{zone}", h: s.handleRemoveDomain},
		{Method: "GET", Path: "/api/v1/domains/{zone}/names", h: s.handleListDomainNames},
		{Method: "GET", Path: "/api/v1/domains/{zone}/records", h: s.handleListDomainRecords},
		{Method: "POST", Path: "/api/v1/domains/{zone}/records", h: s.handleCreateDomainRecord},
		{Method: "PUT", Path: "/api/v1/domains/{zone}/records/{id}", h: s.handleUpdateDomainRecord},
		{Method: "DELETE", Path: "/api/v1/domains/{zone}/records/{id}", h: s.handleDeleteDomainRecord},
		{Method: "POST", Path: "/api/v1/domains/{zone}/records/point", h: s.handlePointDomain},
		{Method: "POST", Path: "/api/v1/domains/{zone}/records/cleanup", h: s.handleCleanupDomainRecords},
		{Method: "GET", Path: "/api/v1/domains/{zone}/follows", h: s.handleListFollowedNames},
		{Method: "DELETE", Path: "/api/v1/domains/{zone}/follows/{name}", h: s.handleUnfollowName},
		{Method: "GET", Path: "/api/v1/domains/challenge-server", h: s.handleGetChallengeServer},
		{Method: "PUT", Path: "/api/v1/domains/challenge-server", h: s.handleUpdateChallengeServer},
		{Method: "POST", Path: "/api/v1/domains/challenge-server/check", h: s.handleCheckChallengeServer},
		{Method: "GET", Path: "/api/v1/domains/{zone}/challenge", h: s.handleGetDomainChallenge},
		{Method: "POST", Path: "/api/v1/domains/{zone}/challenge/delegation", h: s.handleDelegateDomainChallenge},
		{Method: "POST", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/run", h: s.handleRunService},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/git", h: s.handleGetGitSource},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/auto-deploy", h: s.handleGetAutoDeploy},
		{Method: "PUT", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/auto-deploy", h: s.handleSetAutoDeploy},
		{Method: "POST", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/auto-deploy/webhook", h: s.handleCreateDeployWebhook},
		{Method: "DELETE", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/auto-deploy/webhook", h: s.handleDeleteDeployWebhook},
		{Method: "POST", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/auto-deploy/check", h: s.handleCheckImage},
		{Method: "PUT", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/git", h: s.handleSetGitSource},
		{Method: "DELETE", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/git", h: s.handleDeleteGitSource},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/git/build-settings", h: s.handleGetBuildSettings},
		{Method: "PUT", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/git/build-settings", h: s.handleSetBuildSettings},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/builds", h: s.handleServiceBuilds},
		{Method: "POST", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/builds", h: s.handleStartBuild},
		{Method: "GET", Path: "/api/v1/builds", h: s.handleRecentBuilds},
		{Method: "GET", Path: "/api/v1/git/sources", h: s.handleListGitSources},
		{Method: "POST", Path: "/api/v1/builds/{id}/deploy", h: s.handleDeployBuild},
		{Method: "POST", Path: "/api/v1/hooks/git/{id}", Public: true, h: s.handleGitWebhook},
		{Method: "POST", Path: "/api/v1/hooks/image/{token}", Public: true, h: s.handleImageWebhook},
		{Method: "POST", Path: "/api/v1/hooks/github-app/{id}", Public: true, h: s.handleGitHubAppWebhook},
		{Method: "GET", Path: "/api/v1/gitserver", h: s.handleGetGitServer},
		{Method: "PUT", Path: "/api/v1/gitserver", h: s.handleSetGitServer},
		{Method: "GET", Path: "/api/v1/gitserver/credentials", h: s.handleGitServerCredentials},
		{Method: "GET", Path: "/api/v1/gitserver/dumps", h: s.handleListGitServerDumps},
		{Method: "POST", Path: "/api/v1/gitserver/dumps", h: s.handleCreateGitServerDump},
		{Method: "GET", Path: "/api/v1/integrations/git", h: s.handleListGitConnections},
		{Method: "POST", Path: "/api/v1/integrations/git", h: s.handleCreateGitConnection},
		{Method: "GET", Path: "/api/v1/integrations/git/{connection}", h: s.handleGetGitConnection},
		{Method: "DELETE", Path: "/api/v1/integrations/git/{connection}", h: s.handleDeleteGitConnection},
		{Method: "GET", Path: "/api/v1/integrations/git/{connection}/repos", h: s.handleListGitRepos},
		{Method: "GET", Path: "/api/v1/integrations/git/{connection}/branches", h: s.handleListGitBranches},
		{Method: "POST", Path: "/api/v1/integrations/github/manifest", h: s.handleGitHubManifest},
		{Method: "GET", Path: "/api/v1/integrations/github/callback", h: s.handleGitHubCallback},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/jobs", h: s.handleListJobs},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/jobs/{job}", h: s.handleGetJob},
		{Method: "PUT", Path: "/api/v1/projects/{project}/environments/{env}/jobs/{job}", h: s.handleApplyJob},
		{Method: "DELETE", Path: "/api/v1/projects/{project}/environments/{env}/jobs/{job}", h: s.handleDeleteJob},
		{Method: "POST", Path: "/api/v1/projects/{project}/environments/{env}/jobs/{job}/runs", h: s.handleRunJob},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/jobs/{job}/runs", h: s.handleJobRuns},
		{Method: "GET", Path: "/api/v1/jobs", h: s.handleListAllJobs},
		{Method: "GET", Path: "/api/v1/runs/{id}", h: s.handleGetRun},
		{Method: "POST", Path: "/api/v1/runs/{id}/cancel", h: s.handleCancelRun},
		{Method: "GET", Path: "/api/v1/health/services", h: s.handleServiceHealth},
		{Method: "GET", Path: "/api/v1/health/incidents", h: s.handleIncidents},
		{Method: "GET", Path: "/api/v1/services", h: s.handleListAllServices},
		{Method: "GET", Path: "/api/v1/tasks", h: s.handleListTasks},
		{Method: "GET", Path: "/api/v1/alerts/channels", h: s.handleListAlertChannels},
		{Method: "POST", Path: "/api/v1/alerts/channels", h: s.handleCreateAlertChannel},
		{Method: "PUT", Path: "/api/v1/alerts/channels/{id}", h: s.handleUpdateAlertChannel},
		{Method: "DELETE", Path: "/api/v1/alerts/channels/{id}", h: s.handleDeleteAlertChannel},
		{Method: "POST", Path: "/api/v1/alerts/channels/{id}/test", h: s.handleTestAlertChannel},
		{Method: "GET", Path: "/api/v1/alerts/rules", h: s.handleListAlertRules},
		{Method: "POST", Path: "/api/v1/alerts/rules", h: s.handleCreateAlertRule},
		{Method: "PUT", Path: "/api/v1/alerts/rules/{id}", h: s.handleUpdateAlertRule},
		{Method: "DELETE", Path: "/api/v1/alerts/rules/{id}", h: s.handleDeleteAlertRule},
		{Method: "POST", Path: "/api/v1/alerts/rules/defaults", h: s.handleRestoreAlertDefaults},
		{Method: "GET", Path: "/api/v1/alerts/active", h: s.handleActiveAlerts},
		{Method: "GET", Path: "/api/v1/settings/smtp", h: s.handleGetSMTP},
		{Method: "PUT", Path: "/api/v1/settings/smtp", h: s.handleSetSMTP},
		{Method: "DELETE", Path: "/api/v1/settings/smtp", h: s.handleDeleteSMTP},
		{Method: "POST", Path: "/api/v1/settings/smtp/test", h: s.handleTestSMTP},
		{Method: "GET", Path: "/api/v1/readiness", h: s.handleGetReadiness},
		{Method: "PUT", Path: "/api/v1/readiness/accepted", h: s.handleAcceptRisk},
		{Method: "DELETE", Path: "/api/v1/readiness/accepted", h: s.handleUnacceptRisk},
		{Method: "GET", Path: "/api/v1/settings/heartbeat", h: s.handleGetHeartbeat},
		{Method: "PUT", Path: "/api/v1/settings/heartbeat", h: s.handleSetHeartbeat},
		{Method: "DELETE", Path: "/api/v1/settings/heartbeat", h: s.handleDeleteHeartbeat},
		{Method: "POST", Path: "/api/v1/settings/heartbeat/test", h: s.handleTestHeartbeat},
		{Method: "GET", Path: "/api/v1/alerts/events", h: s.handleAlertEvents},
		{Method: "GET", Path: "/api/v1/traffic", h: s.handleTraffic},
		{Method: "GET", Path: "/api/v1/traffic/map", h: s.handleTrafficMap},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/traffic", h: s.handleEnvironmentTraffic},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/traffic", h: s.handleServiceTraffic},
		{Method: "GET", Path: "/api/v1/logs", h: s.handleQueryLogs},
		{Method: "GET", Path: "/api/v1/logs/tail", h: s.handleTailLogs},
		{Method: "POST", Path: "/api/v1/tasks/{id}/restart", h: s.handleRestartTask},
		{Method: "GET", Path: "/api/v1/tasks/{id}/exec", h: s.handleExec},
		{Method: "GET", Path: "/api/v1/firewall/policies", h: s.handleListFirewallPolicies},
		{Method: "POST", Path: "/api/v1/firewall/policies", h: s.handleCreateFirewallPolicy},
		{Method: "PUT", Path: "/api/v1/firewall/policies/{id}", h: s.handleUpdateFirewallPolicy},
		{Method: "DELETE", Path: "/api/v1/firewall/policies/{id}", h: s.handleDeleteFirewallPolicy},
		{Method: "GET", Path: "/api/v1/firewall/nodes/{id}/effective", h: s.handleEffectiveFirewall},
		{Method: "GET", Path: "/api/v1/firewall/drops", h: s.handleFirewallDrops},
		{Method: "GET", Path: "/api/v1/firewall/counters", h: s.handleFirewallCounters},
		{Method: "GET", Path: "/api/v1/firewall/ssh", h: s.handleGetFirewallSSH},
		{Method: "PUT", Path: "/api/v1/firewall/ssh", h: s.handleSetFirewallSSH},
		{Method: "GET", Path: "/api/v1/firewall/address-book", h: s.handleFirewallAddressBook},
		{Method: "GET", Path: "/api/v1/firewall/blocks", h: s.handleListFirewallBlocks},
		{Method: "POST", Path: "/api/v1/firewall/blocks", h: s.handleCreateFirewallBlock},
		{Method: "DELETE", Path: "/api/v1/firewall/blocks/{id}", h: s.handleDeleteFirewallBlock},
		{Method: "GET", Path: "/api/v1/nodes/{id}/firewall", h: s.handleNodeFirewall},
		{Method: "GET", Path: "/api/v1/security-groups", h: s.handleListAllSecurityGroups},
		{Method: "GET", Path: "/api/v1/projects/{project}/security-groups", h: s.handleListSecurityGroups},
		{Method: "POST", Path: "/api/v1/projects/{project}/security-groups", h: s.handleCreateSecurityGroup},
		{Method: "POST", Path: "/api/v1/projects/{project}/security-groups/preview", h: s.handlePreviewSecurityGroup},
		{Method: "GET", Path: "/api/v1/projects/{project}/security-groups/{group}", h: s.handleGetSecurityGroup},
		{Method: "PUT", Path: "/api/v1/projects/{project}/security-groups/{group}", h: s.handleUpdateSecurityGroup},
		{Method: "DELETE", Path: "/api/v1/projects/{project}/security-groups/{group}", h: s.handleDeleteSecurityGroup},
		{Method: "GET", Path: "/api/v1/projects/{project}/environments/{env}/services/{service}/security", h: s.handleServiceSecurity},
		{Method: "POST", Path: "/api/v1/network/reachability", h: s.handleReachability},
		{Method: "GET", Path: "/api/v1/network/ipam", h: s.handleIPAM},
		{Method: "GET", Path: "/api/v1/middlewares", h: s.handleListAllMiddlewares},
		{Method: "GET", Path: "/api/v1/projects/{project}/middlewares", h: s.handleListMiddlewares},
		{Method: "POST", Path: "/api/v1/projects/{project}/middlewares", h: s.handleCreateMiddleware},
		{Method: "PUT", Path: "/api/v1/projects/{project}/middlewares/{middleware}", h: s.handleUpdateMiddleware},
		{Method: "DELETE", Path: "/api/v1/projects/{project}/middlewares/{middleware}", h: s.handleDeleteMiddleware},
		{Method: "GET", Path: "/api/v1/traefik/config", h: s.handleTraefikConfig},
		{Method: "GET", Path: "/api/v1/traefik/settings", h: s.handleGetTraefikSettings},
		{Method: "PUT", Path: "/api/v1/traefik/settings", h: s.handlePutTraefikSettings},
		{Method: "GET", Path: "/api/v1/traefik/custom", h: s.handleGetTraefikCustom},
		{Method: "PUT", Path: "/api/v1/traefik/custom", h: s.handlePutTraefikCustom},
		{Method: "POST", Path: "/api/v1/traefik/custom/validate", h: s.handleValidateTraefikCustom},
		{Method: "GET", Path: "/api/v1/network/throughput", h: s.handleNetworkThroughput},
		{Method: "GET", Path: "/api/v1/network/ipam/history", h: s.handleIPHistory},
		{Method: "GET", Path: "/api/v1/network/dns", h: s.handleDNSRecords},
		{Method: "GET", Path: "/api/v1/network/dns/lookup", h: s.handleDNSLookup},
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.Routes() {
		h := rt.h
		if !rt.Public {
			h = s.requireAuth(s.authorize(rt.Method, rt.Path, h))
		}
		mux.HandleFunc(rt.Method+" "+rt.Path, h)
	}
	mux.Handle("/mcp", s.mcpHandler())
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", s.handleResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", s.handleResourceMetadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.handleAuthServerMetadata)
	mux.HandleFunc("POST /oauth/token", s.handleOAuthToken)
	mux.HandleFunc("POST /oauth/register", s.handleRegisterClient)
	mux.HandleFunc("GET /join.sh", s.handleJoinScript)
	mux.HandleFunc("GET /downloads/{file}", s.handleDownload)
	for pattern, h := range s.internal {
		mux.Handle(pattern, h)
	}
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, CodeNotFound, "no such endpoint")
	})
	mux.HandleFunc("GET /branding/{file}", s.handleBrandingFile)
	mux.Handle("/", spaHandler(s.web, s.brandIndex))

	s.handler = s.recoverPanics(s.logRequests(checkOrigin(securityHeaders(s.blockChanges(s.confirmed(mux))))))
	return s.handler
}

func handleOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(OpenAPISpec)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleSystemTasks(w http.ResponseWriter, _ *http.Request) {
	items := []system.TaskView{}
	if s.system != nil {
		items = s.system.List()
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleMesh(w http.ResponseWriter, r *http.Request) {
	items := []mesh.NodeView{}
	if s.mesh != nil {
		var err error
		if items, err = s.mesh.List(r.Context()); err != nil {
			s.internalError(w, "list mesh", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"meshCidr": mesh.MeshCIDR.String(), "containerCidr": mesh.ContainerCIDR.String(), "serviceCidr": mesh.ServiceCIDR.String(),
		"items": items,
	})
}

func (s *Server) handleServiceHealth(w http.ResponseWriter, r *http.Request) {
	if s.health == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		return
	}
	items, err := s.health.List(r.Context())
	if err != nil {
		s.internalError(w, "service health", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": s.filterItems(r, items, itemServiceField)})
}

func (s *Server) handleIncidents(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListIncidents(r.Context(), r.URL.Query().Get("service"), r.URL.Query().Get("open") == "1", 200)
	if err != nil {
		s.internalError(w, "list incidents", err)
		return
	}
	type view struct {
		store.Incident
		Project     string `json:"project"`
		Environment string `json:"environment"`
		Service     string `json:"service"`
	}
	out := make([]view, 0, len(items))
	for _, i := range items {
		v := view{Incident: i}
		if sv, err := s.store.ServiceByID(r.Context(), i.ServiceID); err == nil {
			v.Project, v.Environment, v.Service = sv.Project, sv.Environment, sv.Name
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": s.filterItems(r, out, itemServiceField)})
}
