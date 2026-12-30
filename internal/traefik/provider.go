// Package traefik generates Traefik's dynamic configuration (§5.7). Traefik
// polls it through its HTTP provider; users never write Traefik config.
package traefik

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"github.com/ridoysheikh/syncloud/internal/agent/edgecache"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/ingress"
)

// Dynamic is the subset of Traefik's dynamic configuration we generate.
type Dynamic struct {
	HTTP HTTPConfig `json:"http"`
	TCP  *TCPConfig `json:"tcp,omitempty"`
	UDP  *UDPConfig `json:"udp,omitempty"`
	TLS  *TLSConfig `json:"tls,omitempty"`
}

// UDPConfig carries public UDP ports of services (Phase 15c).
type UDPConfig struct {
	Routers  map[string]UDPRouter  `json:"routers"`
	Services map[string]UDPService `json:"services"`
}

type UDPRouter struct {
	EntryPoints []string `json:"entryPoints"`
	Service     string   `json:"service"`
}

type UDPService struct {
	LoadBalancer UDPLoadBalancer `json:"loadBalancer"`
}

type UDPLoadBalancer struct {
	Servers []TCPServer `json:"servers"` // {address}
}

// TCPConfig carries the public database endpoints (Phase 12e): TLS is
// terminated by Traefik and routed by SNI.
type TCPConfig struct {
	Routers           map[string]TCPRouter           `json:"routers"`
	Services          map[string]TCPService          `json:"services"`
	Middlewares       map[string]TCPMiddleware       `json:"middlewares,omitempty"`
	ServersTransports map[string]TCPServersTransport `json:"serversTransports,omitempty"`
}

// TCPServersTransport sets how Traefik connects to a TCP service's servers.
type TCPServersTransport struct {
	ProxyProtocol *ProxyProtocol `json:"proxyProtocol,omitempty"`
}

// ProxyProtocol makes Traefik send the client's address first (PROXY protocol).
type ProxyProtocol struct {
	Version int `json:"version"`
}

type TCPRouter struct {
	Rule        string     `json:"rule"`
	EntryPoints []string   `json:"entryPoints"`
	Middlewares []string   `json:"middlewares,omitempty"`
	Service     string     `json:"service"`
	TLS         *RouterTLS `json:"tls,omitempty"`
}

type TCPService struct {
	LoadBalancer TCPLoadBalancer `json:"loadBalancer"`
}

type TCPLoadBalancer struct {
	Servers          []TCPServer `json:"servers"`
	ServersTransport string      `json:"serversTransport,omitempty"`
}

type TCPServer struct {
	Address string `json:"address"`
}

type TCPMiddleware struct {
	IPAllowList *TCPIPAllowList `json:"ipAllowList,omitempty"`
}

type TCPIPAllowList struct {
	SourceRange []string `json:"sourceRange"`
}

// TCPRoute is one public TLS endpoint (a database's), or with Plain a
// public TCP port of a service passed through as is (Phase 15c).
type TCPRoute struct {
	// Host picks the route by SNI; empty takes any TLS connection on the
	// entrypoint (a dedicated port).
	Name, Entrypoint, Host string
	Servers                []string // host:port
	Allow                  []string // client CIDRs (empty: anyone)
	Plain                  bool     // no TLS: any plain connection on the entrypoint
	// Passthrough forwards the TLS connection undecrypted (the server
	// terminates it); ProxyProtocol sends the client's address first, in
	// ProxyVersion of the PROXY protocol (0: version 1).
	Passthrough, ProxyProtocol bool
	ProxyVersion               int
	// Ingress is who serves the route (nil: the controller and edge pools).
	Ingress *ingress.Target
}

// UDPRoute is a public UDP port of a service.
type UDPRoute struct {
	Name, Entrypoint string
	Servers          []string // host:port
	Ingress          *ingress.Target
}

type HTTPConfig struct {
	Routers     map[string]Router     `json:"routers"`
	Services    map[string]Service    `json:"services"`
	Middlewares map[string]Middleware `json:"middlewares,omitempty"`
}

type Router struct {
	Rule        string     `json:"rule"`
	Priority    int        `json:"priority,omitempty"`
	EntryPoints []string   `json:"entryPoints"`
	Middlewares []string   `json:"middlewares,omitempty"`
	Service     string     `json:"service"`
	TLS         *RouterTLS `json:"tls,omitempty"`
}

type RouterTLS struct {
	Passthrough bool `json:"passthrough,omitempty"`
}

type Service struct {
	LoadBalancer LoadBalancer `json:"loadBalancer"`
}

type LoadBalancer struct {
	Servers        []Server       `json:"servers"`
	PassHostHeader bool           `json:"passHostHeader"`
	PassiveHealth  *PassiveHealth `json:"passiveHealthCheck,omitempty"`
}

// PassiveHealth is Traefik's judgement of each server by the requests it
// sends it: MaxFailedAttempts failures in a row within FailureWindow take
// the server out of rotation for that long.
type PassiveHealth struct {
	FailureWindow     string `json:"failureWindow"`
	MaxFailedAttempts int    `json:"maxFailedAttempts"`
}

// FailureWindow is how long Traefik keeps a task it gave up on out of
// rotation (and the span its failures must fall in).
const FailureWindow = "10s"

type Server struct {
	URL string `json:"url"`
}

type Middleware struct {
	StripPrefix    *StripPrefix    `json:"stripPrefix,omitempty"`
	RedirectScheme *RedirectScheme `json:"redirectScheme,omitempty"`
	RedirectRegex  *RedirectRegex  `json:"redirectRegex,omitempty"`
	Retry          *Retry          `json:"retry,omitempty"`
	RateLimit      *RateLimit      `json:"rateLimit,omitempty"`
	BasicAuth      *BasicAuth      `json:"basicAuth,omitempty"`
	IPAllowList    *IPAllowList    `json:"ipAllowList,omitempty"`
	Headers        *Headers        `json:"headers,omitempty"`
	Compress       *Compress       `json:"compress,omitempty"`
	CircuitBreaker *CircuitBreaker `json:"circuitBreaker,omitempty"`
	Buffering      *Buffering      `json:"buffering,omitempty"`
	InFlightReq    *InFlightReq    `json:"inFlightReq,omitempty"`
}

type StripPrefix struct {
	Prefixes []string `json:"prefixes"`
}

type Retry struct {
	Attempts        int    `json:"attempts"`
	InitialInterval string `json:"initialInterval,omitempty"`
}

// ServiceRoute is one public route to a service's tasks (§5.7).
type ServiceRoute struct {
	Name    string
	Host    string
	Servers []string
	// Middlewares are attached presets, in the order to apply them. With
	// OwnRetry set, one of them replaces the default retry.
	Middlewares []string
	OwnRetry    bool
	// Path limits the route to a prefix ("" = the whole host); StripPrefix
	// removes it before forwarding. RedirectTo answers with a permanent
	// redirect to that host instead of forwarding (Phase 15c).
	Path        string
	StripPrefix bool
	RedirectTo  string
	// Ingress is who serves the route (nil: the controller and edge pools).
	Ingress *ingress.Target
	// Protect is its project's protection (nil: none, Phase 25).
	Protect *Protection
}

// Scope is the Traefik replica a configuration is for: Platform replicas
// (the controller and edge pools) serve the dashboard and every project on
// the default ingress; any node serves the projects that chose it (D22).
type Scope struct {
	Node     string
	Platform bool
}

// ControllerScope is the controller's own Traefik.
var ControllerScope = Scope{Platform: true}

func (sc Scope) serves(t *ingress.Target) bool {
	if t == nil {
		return sc.Platform
	}
	return t.Served(sc.Node, sc.Platform)
}

type RedirectScheme struct {
	Scheme    string `json:"scheme"`
	Port      string `json:"port,omitempty"`
	Permanent bool   `json:"permanent"`
}

type RedirectRegex struct {
	Regex       string `json:"regex"`
	Replacement string `json:"replacement"`
	Permanent   bool   `json:"permanent"`
}

type TLSConfig struct {
	Certificates []Certificate         `json:"certificates,omitempty"`
	Options      map[string]TLSOptions `json:"options,omitempty"`
	Stores       map[string]TLSStore   `json:"stores,omitempty"`
}

// TLSStore sets the certificate for connections no other one matches,
// such as clients that send no SNI.
type TLSStore struct {
	DefaultCertificate *Certificate `json:"defaultCertificate,omitempty"`
}

// Certificate holds PEM content inline (Traefik accepts content or a path).
type Certificate struct {
	CertFile string `json:"certFile"`
	KeyFile  string `json:"keyFile"`
}

// Provider serves the dynamic config to Traefik.
type Provider struct {
	// Token must be presented in TokenHeader (the config carries TLS keys).
	Token       string
	TokenHeader string
	// ControllerURL is where Traefik reaches the controller.
	ControllerURL string
	// ControlPeer reports a standby controller's node: its load balancer
	// passes the registry and Git to the leader too.
	ControlPeer func(node string) bool
	// LocalRegistry reports a standby that runs a registry of its own
	// (Phase 30g): it serves images itself, and its token requests go to the
	// standby program at ControllerURL.
	LocalRegistry func(node string) bool
	// RegistryURL is where Traefik reaches the registry ("" disables its route).
	RegistryURL string
	// RegistryEntrypoint is the address of Traefik's own registry entrypoint
	// ("" serves the registry on websecure): TLS connections to the registry
	// host on 443 are passed there, for its longer read timeout.
	RegistryEntrypoint string
	// BaseDomain returns the current base domain ("" until one is set, §5.0.2).
	BaseDomain func() string
	// HTTPSPort is the public HTTPS port when it is not 443 (development).
	HTTPSPort string
	// Certificates returns the TLS certificates to serve.
	Certificates func() []Certificate
	// DefaultCertificate is served when no other certificate matches the
	// SNI, or there is none (nil: Traefik's self-signed one).
	DefaultCertificate func() *Certificate
	// ServiceRoutes returns the routes of user services.
	ServiceRoutes func() []ServiceRoute
	// Middlewares returns the preset middlewares routes refer to.
	Middlewares func() map[string]Middleware
	// Custom returns the validated raw configuration merged into the
	// generated one ("Advanced", §5.7).
	Custom func() map[string]any
	// Near keeps the task addresses nearest to an edge node's load balancer
	// (Phase 30b). Nil: all of them.
	Near func(node string, addrs []string) []string
	// MeshControllerURL is the controller as edge nodes reach it over the
	// private network (§8.5).
	MeshControllerURL func() string
	// Settings returns the global settings (nil: the defaults).
	Settings func() Settings
	// TCPRoutes returns the public database endpoints (only served with a
	// base domain: they need certificates) and public TCP ports of services.
	TCPRoutes func() []TCPRoute
	// UDPRoutes returns public UDP ports of services.
	UDPRoutes func() []UDPRoute
	// GitHost returns the built-in Git server's hostname ("" when it is
	// off, §5.8); GitServerURL is where Traefik reaches it.
	GitHost      func() string
	GitServerURL string
	// ProbeToken, when set, gives every service route a twin for the
	// uptime monitor's probes (requests carrying ProbeHeader with this
	// value), so its checks never count as the service's traffic.
	ProbeToken string
	// EdgePool reports nodes of edge pools (they serve the platform's
	// routes, as the controller does).
	EdgePool func(node string) bool
}

// The uptime monitor marks its probes with ProbeHeader. They reach the app
// through a router and Traefik service named after the route plus
// ProbeSuffix, whose metrics and access lines are left out of traffic
// (port names and domain IDs never contain "_", so no route can collide).
const (
	ProbeHeader = "X-Syncloud-Probe"
	ProbeSuffix = "_probe"
)

// IsProbe reports whether a Traefik router or service name ("svc-…_probe@http")
// is an uptime probe twin.
func IsProbe(name string) bool {
	return strings.HasSuffix(strings.SplitN(name, "@", 2)[0], ProbeSuffix)
}

// AgentRouteName is the TCP route that passes agent.<domain>:443 to the
// agent gateway.
const AgentRouteName = "syncloud-agent"

// RegistryRouteName is the TCP route that passes registry.<domain>:443 to
// the registry entrypoint.
const RegistryRouteName = "syncloud-registry-tls"

const (
	svcController = "syncloud-controller"
	svcRegistry   = "syncloud-registry"
	svcToken      = "syncloud-registry-token"
	svcGit        = "syncloud-git"
	// DevRegistryHost is the registry's hostname before a base domain exists.
	DevRegistryHost = "registry.localhost"
)

// Config builds the controller's dynamic configuration.
func (p *Provider) Config() Dynamic { return p.ConfigFor(ControllerScope) }

// ConfigFor builds the dynamic configuration of one Traefik replica.
func (p *Provider) ConfigFor(sc Scope) Dynamic {
	d := Dynamic{HTTP: HTTPConfig{Routers: map[string]Router{}, Services: map[string]Service{}, Middlewares: map[string]Middleware{}}}
	d.HTTP.Services[svcController] = Service{LoadBalancer: LoadBalancer{Servers: []Server{{URL: p.ControllerURL}}, PassHostHeader: true}}
	if p.RegistryURL != "" {
		d.HTTP.Services[svcRegistry] = Service{LoadBalancer: LoadBalancer{Servers: []Server{{URL: p.RegistryURL}}, PassHostHeader: true}}
	}
	web, websecure := []string{"web"}, []string{"websecure"}

	base := p.BaseDomain()
	var routes []ServiceRoute
	if p.ServiceRoutes != nil {
		for _, r := range p.ServiceRoutes() {
			if sc.serves(r.Ingress) {
				routes = append(routes, r)
			}
		}
	}
	var tcpIn []TCPRoute
	if p.TCPRoutes != nil {
		for _, r := range p.TCPRoutes() {
			if sc.serves(r.Ingress) {
				tcpIn = append(tcpIn, r)
			}
		}
	}
	var udpIn []UDPRoute
	if p.UDPRoutes != nil {
		for _, r := range p.UDPRoutes() {
			if sc.serves(r.Ingress) {
				udpIn = append(udpIn, r)
			}
		}
	}
	set := DefaultSettings()
	if p.Settings != nil {
		set = p.Settings()
	}
	d.TLS = &TLSConfig{Options: set.tlsOptions()}
	var defaults []string
	retry := false
	if len(routes) > 0 {
		// Global defaults first; retry on another task when one fails
		// mid-request (idempotent requests only, §5.7) comes last.
		defaults, retry = set.defaults(&d)
	}
	if p.Middlewares != nil {
		for name, m := range p.Middlewares() {
			d.HTTP.Middlewares[name] = m
		}
	}
	for _, r := range routes {
		chain := append(append([]string{}, defaults...), r.Middlewares...)
		if retry && !r.OwnRetry {
			chain = append(chain, mwRetry)
		}
		rule := hostRule(r.Host)
		wild := strings.HasPrefix(r.Host, "*.")
		if r.Path != "" {
			rule += " && " + pathPrefix(r.Path)
			if r.StripPrefix {
				mw := r.Name + "-strip"
				d.HTTP.Middlewares[mw] = Middleware{StripPrefix: &StripPrefix{Prefixes: []string{r.Path}}}
				chain = append([]string{mw}, chain...)
			}
		}
		if r.RedirectTo != "" {
			mw := r.Name + "-redirect"
			d.HTTP.Middlewares[mw] = Middleware{RedirectRegex: &RedirectRegex{
				Regex: `^https?://[^/]+(.*)`, Replacement: "https://" + hostOnly(r.RedirectTo) + "${1}", Permanent: true}}
			chain = []string{mw}
		}
		// The project's protection (Phase 25) runs first: requests that
		// bypass it skip only its limits, blocked clients get a 403.
		free, full := chain, chain
		if pr := r.Protect; pr != nil {
			free = append(append([]string{}, pr.Always...), chain...)
			full = append(append(append([]string{}, pr.Always...), pr.Limits...), chain...)
		}
		servers := make([]Server, 0, len(r.Servers))
		for _, u := range r.Servers {
			servers = append(servers, Server{URL: u})
		}
		// No active probe: Traefik drops a task on a single failed probe,
		// and a task on another node (reached over WireGuard) fails one now
		// and then without being unhealthy; when a service's tasks all miss
		// at once, every request gets 503 "no available server". It judges
		// by real requests instead, after UnhealthyAfter failures in a row.
		// The controller's own probes (three in a row) cover idle tasks.
		lb := LoadBalancer{Servers: servers, PassHostHeader: true,
			PassiveHealth: &PassiveHealth{FailureWindow: FailureWindow, MaxFailedAttempts: set.unhealthyAfter()}}
		d.HTTP.Services[r.Name] = Service{LoadBalancer: lb}
		if p.ProbeToken != "" && r.RedirectTo == "" {
			// The probe twin: the same chain and tasks, its own metrics. Its
			// longer rule outranks the route's.
			name := r.Name + ProbeSuffix
			d.HTTP.Services[name] = Service{LoadBalancer: lb}
			pr := Router{Rule: "(" + rule + ") && Header(`" + ProbeHeader + "`, `" + p.ProbeToken + "`)",
				EntryPoints: web, Middlewares: free, Service: name}
			pr.Priority = len(pr.Rule) * 10
			if wild {
				pr.Priority = wildcardPriority(len(rule)) + 3
			}
			if base != "" {
				pr.EntryPoints, pr.TLS = websecure, &RouterTLS{}
			}
			d.HTTP.Routers[name] = pr
		}
		// Explicit priorities (Traefik's default is the rule's length, kept
		// here in tens) so a route's twins rank right above it and below
		// any longer rule on the same host.
		prio := len(rule) * 10
		if wild {
			prio = wildcardPriority(len(rule)) // below every exact host
		}
		add := func(name, rule string, mws []string, prio int) {
			if base == "" {
				d.HTTP.Routers[name] = Router{Rule: rule, Priority: prio, EntryPoints: web, Middlewares: mws, Service: r.Name}
				return
			}
			d.HTTP.Routers[name] = Router{Rule: rule, Priority: prio, EntryPoints: websecure, Middlewares: mws, Service: r.Name, TLS: &RouterTLS{}}
			if set.RedirectHTTPS {
				d.HTTP.Routers[name+"-http"] = Router{Rule: rule, Priority: prio, EntryPoints: web, Middlewares: []string{"syncloud-https"}, Service: r.Name}
			} else {
				d.HTTP.Routers[name+"-http"] = Router{Rule: rule, Priority: prio, EntryPoints: web, Middlewares: mws, Service: r.Name}
			}
		}
		add(r.Name, rule, full, prio)
		if pr := r.Protect; pr != nil {
			if cond := pr.bypassRule(); cond != "" && len(pr.Limits) > 0 {
				add(r.Name+"_bypass", "("+rule+") && ("+cond+")", free, prio+1)
			}
			if cond := clientIPs(pr.Deny); cond != "" {
				d.HTTP.Middlewares[MiddlewareDeny] = Middleware{IPAllowList: &IPAllowList{SourceRange: []string{"255.255.255.255/32"}}}
				add(r.Name+"_deny", "("+rule+") && ("+cond+")", []string{MiddlewareDeny}, prio+2)
			}
		}
	}

	if base == "" {
		// No base domain yet: plain HTTP, the dashboard answers on any host.
		if sc.Platform {
			d.HTTP.Routers["syncloud-dashboard"] = Router{Rule: "PathPrefix(`/`)", Priority: 1, EntryPoints: web, Service: svcController}
			if p.RegistryURL != "" {
				d.HTTP.Routers["syncloud-registry"] = Router{Rule: host(DevRegistryHost), EntryPoints: web, Service: svcRegistry}
			}
		}
		// Plain TCP and UDP ports need no certificates.
		var plain []TCPRoute
		for _, r := range tcpIn {
			if r.Plain {
				plain = append(plain, r)
			}
		}
		d.TCP = tcpConfig(plain)
		d.UDP = udpConfig(udpIn)
		return d
	}

	// ACME HTTP-01 challenges must stay on plain HTTP, ahead of the redirects.
	d.HTTP.Routers["syncloud-acme"] = Router{
		Rule: "PathPrefix(`/.well-known/acme-challenge/`)", Priority: 100000, EntryPoints: web, Service: svcController,
	}
	d.HTTP.Middlewares["syncloud-https"] = Middleware{RedirectScheme: &RedirectScheme{Scheme: "https", Port: p.HTTPSPort, Permanent: true}}
	if p.Certificates != nil {
		d.TLS.Certificates = p.Certificates()
	}
	if !sc.Platform {
		// A project's own load balancer: its routes only.
		d.TCP = tcpConfig(tcpIn)
		d.UDP = udpConfig(udpIn)
		return d
	}
	registryHost := "registry." + base
	redirect := host(base) + " || " + host(registryHost)
	if p.GitHost != nil {
		if gh := p.GitHost(); gh != "" {
			d.HTTP.Services[svcGit] = Service{LoadBalancer: LoadBalancer{Servers: []Server{{URL: p.GitServerURL}}, PassHostHeader: true}}
			d.HTTP.Routers[svcGit] = Router{Rule: host(gh), EntryPoints: websecure, Service: svcGit, TLS: &RouterTLS{}}
			redirect += " || " + host(gh)
		}
	}
	d.HTTP.Routers["syncloud-https-redirect"] = Router{
		Rule: redirect, EntryPoints: web, Middlewares: []string{"syncloud-https"}, Service: svcController,
	}
	// Anything else on HTTP (the bare IP, unknown hosts) goes to the dashboard.
	target := "https://" + base
	if p.HTTPSPort != "" {
		target += ":" + p.HTTPSPort
	}
	d.HTTP.Middlewares["syncloud-to-dashboard"] = Middleware{RedirectRegex: &RedirectRegex{
		Regex: `^https?://[^/]+/(.*)`, Replacement: target + "/${1}", Permanent: false,
	}}
	d.HTTP.Routers["syncloud-catchall"] = Router{
		Rule: "PathPrefix(`/`)", Priority: 1, EntryPoints: web, Middlewares: []string{"syncloud-to-dashboard"}, Service: svcController,
	}
	d.HTTP.Routers["syncloud-dashboard"] = Router{Rule: host(base), EntryPoints: websecure, Service: svcController, TLS: &RouterTLS{}}
	var tcpRoutes []TCPRoute
	if p.RegistryURL != "" {
		eps := websecure
		if p.RegistryEntrypoint != "" {
			// Only there: an HTTPS router for the host on websecure would take
			// the connections ahead of the TCP route.
			eps = []string{"registry"}
			tcpRoutes = append(tcpRoutes, TCPRoute{Name: RegistryRouteName, Entrypoint: "websecure", Host: registryHost,
				Servers: []string{p.RegistryEntrypoint}, Passthrough: true, ProxyProtocol: true})
		}
		d.HTTP.Routers["syncloud-registry"] = Router{Rule: host(registryHost), EntryPoints: eps, Service: svcRegistry, TLS: &RouterTLS{}}
	}
	if p.DefaultCertificate != nil {
		if c := p.DefaultCertificate(); c != nil {
			d.TLS.Stores = map[string]TLSStore{"default": {DefaultCertificate: c}}
		}
	}
	d.TCP = tcpConfig(append(tcpRoutes, tcpIn...))
	d.UDP = udpConfig(udpIn)
	return d
}

func udpConfig(routes []UDPRoute) *UDPConfig {
	c := &UDPConfig{Routers: map[string]UDPRouter{}, Services: map[string]UDPService{}}
	for _, r := range routes {
		if len(r.Servers) == 0 {
			continue
		}
		lb := UDPLoadBalancer{}
		for _, a := range r.Servers {
			lb.Servers = append(lb.Servers, TCPServer{Address: a})
		}
		c.Services[r.Name] = UDPService{LoadBalancer: lb}
		c.Routers[r.Name] = UDPRouter{EntryPoints: []string{r.Entrypoint}, Service: r.Name}
	}
	if len(c.Routers) == 0 {
		return nil
	}
	return c
}

func tcpConfig(routes []TCPRoute) *TCPConfig {
	if len(routes) == 0 {
		return nil
	}
	c := &TCPConfig{Routers: map[string]TCPRouter{}, Services: map[string]TCPService{}, Middlewares: map[string]TCPMiddleware{}, ServersTransports: map[string]TCPServersTransport{}}
	for _, r := range routes {
		if len(r.Servers) == 0 {
			continue // nothing to serve yet (no running primary)
		}
		lb := TCPLoadBalancer{}
		for _, a := range r.Servers {
			lb.Servers = append(lb.Servers, TCPServer{Address: a})
		}
		if r.ProxyProtocol {
			v := r.ProxyVersion
			if v != 2 {
				v = 1
			}
			c.ServersTransports[r.Name] = TCPServersTransport{ProxyProtocol: &ProxyProtocol{Version: v}}
			lb.ServersTransport = r.Name
		}
		c.Services[r.Name] = TCPService{LoadBalancer: lb}
		rt := TCPRouter{Rule: hostSNI(r.Host), EntryPoints: []string{r.Entrypoint}, Service: r.Name, TLS: &RouterTLS{Passthrough: r.Passthrough}}
		if r.Host == "" {
			rt.Rule = "HostSNI(`*`)" // TLS with any name, or none
		}
		if r.Plain {
			rt.Rule, rt.TLS = "HostSNI(`*`)", nil // raw TCP: no TLS, any client
		}
		if len(r.Allow) > 0 {
			mw := r.Name + "-allow"
			c.Middlewares[mw] = TCPMiddleware{IPAllowList: &TCPIPAllowList{SourceRange: r.Allow}}
			rt.Middlewares = []string{mw}
		}
		c.Routers[r.Name] = rt
	}
	if len(c.Routers) == 0 {
		return nil
	}
	return c
}

// hostSNI is host's TLS counterpart.
func hostSNI(h string) string {
	if !hostSafe.MatchString(h) {
		h = "invalid.invalid"
	}
	return "HostSNI(`" + h + "`)"
}

var hostSafe = regexp.MustCompile(`^[a-z0-9.-]+$`)

var wildHostSafe = regexp.MustCompile(`^\*\.[a-z0-9.-]+$`)

// hostRule is host for the host of a service's domain, which may be a
// wildcard (*.example.com): one label only, so the rule matches what the
// wildcard certificate covers.
func hostRule(h string) string {
	if !wildHostSafe.MatchString(h) {
		return host(h)
	}
	return "HostRegexp(`^[^.]+\\." + strings.ReplaceAll(strings.TrimPrefix(h, "*."), ".", "\\.") + "$`)"
}

// wildcardPriority ranks a wildcard route among wildcard routes (the longer
// rule, the more specific) in a band below the shortest exact rule's, so an
// exact host always beats a wildcard whatever their lengths.
func wildcardPriority(ruleLen int) int { return 10 + min(ruleLen, 95) }

var pathSafe = regexp.MustCompile(`^(/[A-Za-z0-9._~!$&'()*+,;=:@%-]+)+$`)

// pathPrefix builds a PathPrefix matcher; paths are validated before they
// are stored.
func pathPrefix(p string) string {
	if !pathSafe.MatchString(p) || strings.Contains(p, "`") {
		p = "/invalid.invalid"
	}
	return "PathPrefix(`" + p + "`)"
}

// hostOnly guards a redirect target.
func hostOnly(h string) string {
	if !hostSafe.MatchString(h) {
		return "invalid.invalid"
	}
	return h
}

// host builds a Host matcher. Domains are validated before they are stored;
// this is a last guard against breaking out of the rule's backticks.
func host(h string) string {
	if !hostSafe.MatchString(h) {
		h = "invalid.invalid"
	}
	return "Host(`" + h + "`)"
}

func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(p.TokenHeader)), []byte(p.Token)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	ports := r.URL.Query().Get("ports") != ""
	if node := r.URL.Query().Get("edge"); node != "" {
		out := p.edgeConfig(node)
		// full=1: the copy a node keeps for while the controller is away.
		if r.URL.Query().Get("full") == "" && p.nearest(out, node) {
			w.Header().Set(NarrowedHeader, "1")
		}
		_ = json.NewEncoder(w).Encode(splitPorts(out, ports))
		return
	}
	// The controller's own Traefik keeps every server: nothing could widen
	// its list while the controller is down.
	_ = json.NewEncoder(w).Encode(splitPorts(p.Merged(), ports))
}

// EdgeConfig is the configuration for a node's Traefik (§8.5): on an edge
// pool node the controller's routes and certificates, on a project's own
// load balancer only that project's routes (D22), with the controller
// reached over the private network; the registry stays on the controller's
// own Traefik.
func (p *Provider) EdgeConfig(node string) map[string]any {
	out := p.edgeConfig(node)
	p.nearest(out, node)
	return out
}

// edgeConfig is EdgeConfig with every server.
func (p *Provider) edgeConfig(node string) map[string]any {
	sc := Scope{Node: node, Platform: p.EdgePool != nil && p.EdgePool(node)}
	var out map[string]any
	b, _ := json.Marshal(p.ConfigFor(sc))
	_ = json.Unmarshal(b, &out)
	if sc.Platform && p.Custom != nil {
		MergeCustom(out, p.Custom())
	}
	// Agents reach the controller's own Traefik: the gateway's PROXY port
	// is loopback only (edges could only pass on their own address).
	if t, ok := out["tcp"].(map[string]any); ok {
		for _, k := range []string{"routers", "services", "serversTransports"} {
			if m, ok := t[k].(map[string]any); ok {
				delete(m, AgentRouteName)
				delete(m, RegistryRouteName)
			}
		}
	}
	h, _ := out["http"].(map[string]any)
	if h == nil {
		return out
	}
	// The registry and Git listen on the leader only: ordinary edges leave
	// them out; a standby passes them to the leader's private listener.
	peer := p.ControlPeer != nil && p.MeshControllerURL != nil && p.ControlPeer(node)
	own := peer && p.LocalRegistry != nil && p.LocalRegistry(node)
	if svcs, ok := h["services"].(map[string]any); ok {
		if p.MeshControllerURL != nil {
			toLeader := map[string]any{"loadBalancer": map[string]any{"servers": []any{map[string]any{"url": p.MeshControllerURL()}}, "passHostHeader": true}}
			svcs[svcController] = toLeader
			for _, name := range []string{svcRegistry, svcGit} {
				if _, ok := svcs[name]; ok && peer && !(own && name == svcRegistry) {
					svcs[name] = toLeader
				}
			}
		}
		if !peer {
			delete(svcs, svcRegistry)
			delete(svcs, svcGit)
		}
	}
	if routers, ok := h["routers"].(map[string]any); ok {
		if !peer {
			delete(routers, "syncloud-registry")
			delete(routers, svcGit)
		} else if r, ok := routers["syncloud-registry"].(map[string]any); ok && r["tls"] != nil {
			// The loopback entrypoint behind the registry's own route is
			// the controller's alone.
			r["entryPoints"] = []any{"websecure"}
		}
		if _, ok := routers["syncloud-registry"]; ok && own && p.BaseDomain() != "" {
			routers[svcToken] = map[string]any{"rule": "Host(`" + p.BaseDomain() + "`) && Path(`/api/v1/registry/token`)",
				"priority": 100, "entryPoints": []any{"websecure"}, "service": svcToken, "tls": map[string]any{}}
			if svcs, ok := h["services"].(map[string]any); ok {
				svcs[svcToken] = map[string]any{"loadBalancer": map[string]any{"servers": []any{map[string]any{"url": p.ControllerURL}}, "passHostHeader": true}}
			}
		}
	}
	return out
}

// Generated is the configuration without the custom part, as a map.
func (p *Provider) Generated() map[string]any {
	var out map[string]any
	b, _ := json.Marshal(p.Config())
	_ = json.Unmarshal(b, &out)
	return out
}

// Merged is the generated configuration with the custom one added.
func (p *Provider) Merged() map[string]any {
	var out map[string]any
	b, _ := json.Marshal(p.Config())
	_ = json.Unmarshal(b, &out)
	if p.Custom != nil {
		MergeCustom(out, p.Custom())
	}
	return out
}

// MergeCustom adds custom routers, services, middlewares and transports
// (validated not to collide with generated names) to a configuration.
func MergeCustom(out, custom map[string]any) {
	for proto, sections := range custom {
		secs, ok := sections.(map[string]any)
		if !ok {
			continue
		}
		dst, _ := out[proto].(map[string]any)
		if dst == nil {
			dst = map[string]any{}
			out[proto] = dst
		}
		for sec, entries := range secs {
			ents, ok := entries.(map[string]any)
			if !ok {
				continue
			}
			d, _ := dst[sec].(map[string]any)
			if d == nil {
				d = map[string]any{}
				dst[sec] = d
			}
			for name, v := range ents {
				if _, taken := d[name]; !taken {
					d[name] = v
				}
			}
		}
	}
}

// Redacted is the served configuration for display: certificates and keys
// are replaced by their sizes.
func (p *Provider) Redacted() map[string]any {
	out := p.Merged()
	if tls, ok := out["tls"].(map[string]any); ok {
		certs, _ := tls["certificates"].([]any)
		if stores, ok := tls["stores"].(map[string]any); ok {
			for _, st := range stores {
				if m, ok := st.(map[string]any); ok && m["defaultCertificate"] != nil {
					certs = append(certs, m["defaultCertificate"])
				}
			}
		}
		for _, c := range certs {
			if m, ok := c.(map[string]any); ok {
				for _, k := range []string{"certFile", "keyFile"} {
					if s, ok := m[k].(string); ok {
						m[k] = fmt.Sprintf("(PEM, %d bytes, redacted)", len(s))
					}
				}
			}
		}
	}
	if http, ok := out["http"].(map[string]any); ok {
		if mws, ok := http["middlewares"].(map[string]any); ok {
			for _, mw := range mws {
				if m, ok := mw.(map[string]any); ok {
					if ba, ok := m["basicAuth"].(map[string]any); ok {
						if users, ok := ba["users"].([]any); ok {
							for i, u := range users {
								if s, ok := u.(string); ok {
									name, _, _ := strings.Cut(s, ":")
									users[i] = name + ":(hash redacted)"
								}
							}
						}
					}
					if rl, ok := m["rateLimit"].(map[string]any); ok {
						if rd, ok := rl["redis"].(map[string]any); ok && rd["password"] != nil {
							rd["password"] = "(redacted)"
						}
					}
				}
			}
		}
		// Header matchers carry secrets (bypass headers, the probe token).
		if routers, ok := http["routers"].(map[string]any); ok {
			for _, rt := range routers {
				if m, ok := rt.(map[string]any); ok {
					if rule, ok := m["rule"].(string); ok {
						m["rule"] = headerValue.ReplaceAllString(rule, "Header(`$1`, `(redacted)`)")
					}
				}
			}
		}
	}
	return out
}

var headerValue = regexp.MustCompile("Header\\(`([^`]+)`, `[^`]*`\\)")

// NarrowedHeader marks an answer that holds only the nearest servers.
const NarrowedHeader = edgecache.NarrowedHeader

// nearest narrows every load balancer of a configuration to the servers
// nearest to the node. One with sticky sessions keeps them all: a visitor
// would change server when the list widens. It reports whether it left any
// server out.
func (p *Provider) nearest(out map[string]any, node string) (narrowed bool) {
	if p.Near == nil {
		return false
	}
	for _, proto := range []string{"http", "tcp", "udp"} {
		sec, _ := out[proto].(map[string]any)
		services, _ := sec["services"].(map[string]any)
		for _, svc := range services {
			m, _ := svc.(map[string]any)
			lb, _ := m["loadBalancer"].(map[string]any)
			servers, _ := lb["servers"].([]any)
			if len(servers) < 2 || lb["sticky"] != nil {
				continue
			}
			addr := func(server any) string {
				s, _ := server.(map[string]any)
				if u, ok := s["url"].(string); ok {
					return u
				}
				a, _ := s["address"].(string)
				return a
			}
			addrs := make([]string, len(servers))
			for i, s := range servers {
				addrs[i] = addr(s)
			}
			near := p.Near(node, addrs)
			kept := slices.DeleteFunc(slices.Clone(servers), func(s any) bool { return !slices.Contains(near, addr(s)) })
			narrowed = narrowed || len(kept) < len(servers)
			lb["servers"] = kept
		}
	}
	return narrowed
}
