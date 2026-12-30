// Package system runs the platform's own components as system tasks on the
// controller node (D20, §5.0): Traefik, the registry, the optional Git
// server, VictoriaMetrics and VictoriaLogs. Versions are pinned per
// SynCloud release.
package system

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/agent/edgecache"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/traefik"
)

// Release manifest: tested image versions for this SynCloud release.
const (
	ImageTraefik         = "traefik:v3.7.13"
	ImageVictoriaMetrics = "victoriametrics/victoria-metrics:v1.153.0"
	ImageVictoriaLogs    = "victoriametrics/victoria-logs:v1.53.0"
	ImageRegistry        = "registry:3.1.2"
	ImageForgejo         = "codeberg.org/forgejo/forgejo:13.0.5-rootless"
	// PostgresTag17 and PostgresTag18 tag the managed PostgreSQL image,
	// built from images/postgres per major version (make postgres-image).
	PostgresTag17 = "17-r5"
	PostgresTag18 = "18-r4"
)

// PostgresTags maps each offered major version to its image tag.
var PostgresTags = map[string]string{"17": PostgresTag17, "18": PostgresTag18}

// The managed PostgreSQL images are public on Docker Hub, built from this
// repository (make postgres-publish). The digest pins the exact build: after
// changing images/postgres, raise the tag above, publish and put the new
// digest here.
const (
	postgres17 = PostgresHubImage + ":" + PostgresTag17 + "@sha256:9c6d35e33b212855f6473f0f153f45fba91d2429d7945045c45b9cb87e2f76c1"
	postgres18 = PostgresHubImage + ":" + PostgresTag18 + "@sha256:09cd790ad5cb80cb90fd6278011b464bd7c72553fee3dbd584ed5e4b2231642e"
)

// PostgresHubImage is the images' repository on Docker Hub.
const PostgresHubImage = "docker.io/ridoysheikh778/syncloud-postgres"

// PostgresImages maps each offered PostgreSQL major version to its image.
var PostgresImages = map[string]string{"17": postgres17, "18": postgres18}

// PostgresFormerImages is what these builds were called while releases
// carried them (1.4.2 and older): a member already running one needs no
// restart. It names exact builds, so a new tag is not in it.
var PostgresFormerImages = map[string]string{
	PostgresHubImage + ":17-r5@sha256:9c6d35e33b212855f6473f0f153f45fba91d2429d7945045c45b9cb87e2f76c1": "@registry/syncloud-system/postgres:17-r5",
	PostgresHubImage + ":18-r4@sha256:09cd790ad5cb80cb90fd6278011b464bd7c72553fee3dbd584ed5e4b2231642e": "@registry/syncloud-system/postgres:18-r4",
}

// GitServerAddr is where the built-in Git server listens (host network,
// loopback): Traefik and the controller reach it there.
const GitServerAddr = "127.0.0.1:3002"

// GitServerTaskID is the built-in Git server's system task.
const GitServerTaskID = "sys-git"

// RegistryAddr is where Traefik (host network) reaches the registry.
const RegistryAddr = "127.0.0.1:5000"

// RegistryEntrypointAddr is Traefik's loopback entrypoint for the registry:
// connections to the registry host on 443 are passed to it, so pushes get
// a longer read timeout than the public entrypoints.
const RegistryEntrypointAddr = "127.0.0.1:5003"

// RegistryCopyAddr is the temporary registry that images are copied into
// while the registry switches storage (Phase 19); only the controller uses it.
const RegistryCopyAddr = "127.0.0.1:5002"

// The registries' debug servers. Every component runs in the host network,
// so no two may share an address: a registry whose debug port is taken
// exits at once (TestLoopbackAddressesUnique).
const (
	RegistryDebugAddr     = "127.0.0.1:5001"
	RegistryCopyDebugAddr = "127.0.0.1:5004"
)

// RegistryCopyTaskID is that temporary registry's system task.
const RegistryCopyTaskID = "sys-registry-copy"

// Network is the Docker bridge network system components share.
const Network = "syncloud-system"

// TaskIDPrefix marks system tasks; unknown ones found on the node are removed.
const TaskIDPrefix = "sys-"

type Config struct {
	// Node runs the system tasks: the leading controller's server ("":
	// ctl-0). It does not change while the controller runs.
	Node string
	// Peers are the other control servers (standby controllers). Each runs
	// a registry too once the images are on shared storage (Phase 30g).
	Peers []string
	// ControllerURL is how Traefik (host network) reaches the controller API.
	ControllerURL string
	// HTTPAddr and HTTPSAddr are Traefik's public entrypoints (":80"/":443"; high ports in dev).
	HTTPAddr  string
	HTTPSAddr string
	// AdminAddr serves Traefik's ping and Prometheus metrics (loopback only).
	AdminAddr string
	// DatabaseEntrypoints are the public database entrypoints (name -> address).
	DatabaseEntrypoints map[string]string
	// PortEntrypoints are the entrypoints of public TCP/UDP ports users
	// opened. They change often, so a second Traefik serves them: opening a
	// port never restarts the one carrying HTTP and the agent connections.
	PortEntrypoints map[string]string
	// TraefikToken authenticates Traefik to the controller's config endpoint.
	TraefikToken string
	// RegistryRealm is the token endpoint URL Docker clients are sent to.
	RegistryRealm string
	// RegistryTokenCert is the absolute path of the token issuer certificate.
	RegistryTokenCert string
	// RegistryReadOnly rejects pushes while garbage collection runs; pulls
	// keep working.
	RegistryReadOnly bool
	// RegistryS3 keeps the registry's images in S3 (nil = the local volume).
	RegistryS3 *RegistryS3
	// RegistryCopy runs the temporary registry on the storage being
	// switched to (nil = none).
	RegistryCopy *RegistryCopy
	// TraefikSettings adds the global static Traefik flags (§5.7).
	TraefikSettings traefik.Settings
	// Drill: a recovery rehearsal. The registry takes no writes and the Git
	// server sends nothing outside.
	Drill bool
	// GitServer runs the built-in Forgejo when set.
	GitServer *GitServerConfig
}

// RegistryS3 is a bucket (and optional prefix) the registry keeps its
// images in, with the S3 endpoint's credentials. Layer downloads are
// redirected to presigned S3 URLs, so nodes fetch layers from the bucket.
type RegistryS3 struct {
	URL             string // http(s)://host[:port]
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	PathStyle       bool
	Bucket          string
	Prefix          string // "" = the bucket root
}

// RegistryCopy is the temporary registry's storage (S3 nil = the local volume).
type RegistryCopy struct{ S3 *RegistryS3 }

// GitServerConfig is the built-in Git server (Forgejo).
type GitServerConfig struct {
	// RootURL is its public address (https://git.<base-domain>/, or the
	// loopback address before a base domain exists).
	RootURL string
	// SecretKey and InternalToken are Forgejo's own secrets, generated once.
	SecretKey     string
	InternalToken string
	// CADir holds the cluster's self-signed certificates (private networks)
	// for Forgejo to trust, so its webhooks reach the dashboard ("" = none).
	CADir string
	// Frozen: a move is copying the server. The changed settings make the
	// container anew, which ends pushes under way.
	Frozen bool
}

// Component describes one system task for the dashboard.
type Component struct {
	TaskID      string
	Name        string
	Description string
	// spec returns nil when the component is turned off.
	spec func(Config) *agentv1.TaskSpec
	// peers reports that the other control servers run it too.
	peers func(Config) bool
}

// replicatedRegistry: several registries need the same bucket behind them.
func replicatedRegistry(c Config) bool { return len(c.Peers) > 0 && c.RegistryS3 != nil && !c.Drill }

// standbyStores: each standby keeps stores a copy of the metrics and logs
// can be written to.
func standbyStores(c Config) bool { return len(c.Peers) > 0 && !c.Drill }

var Components = []Component{
	{
		TaskID: "sys-traefik", Name: "Traefik", Description: "Edge proxy: routes and TLS from the controller (§5.7)",
		spec: traefikSpec,
	},
	{
		TaskID: traefik.PortsTaskID, Name: "Port proxy", Description: "Public TCP/UDP ports of services and databases, apart from the HTTP edge",
		spec: portsSpec,
	},
	{
		TaskID: "sys-registry", Name: "Registry", Description: "Private Docker registry with token auth (§5.9)",
		spec: registrySpec, peers: replicatedRegistry,
	},
	{
		TaskID: RegistryCopyTaskID, Name: "Registry copy", Description: "Temporary registry while images move to new storage (Phase 19)",
		spec: registryCopySpec,
	},
	{
		TaskID: GitServerTaskID, Name: "Git server", Description: "Built-in Forgejo: private Git repositories (§5.8), optional",
		spec: gitServerSpec,
	},
	{
		TaskID: "sys-victoriametrics", Name: "VictoriaMetrics", Description: "Metrics store (§9.1)",
		spec: func(Config) *agentv1.TaskSpec {
			return &agentv1.TaskSpec{
				TaskId: "sys-victoriametrics", Name: "syncloud-victoriametrics", Image: ImageVictoriaMetrics,
				// Data arrives within seconds (pushes and 10s scrapes): show it
				// sooner than the 30s default.
				Command:     []string{"-storageDataPath=/storage", "-retentionPeriod=15d", "-httpListenAddr=:8428", "-search.latencyOffset=10s"},
				Ports:       []*agentv1.PortBinding{{HostIp: "127.0.0.1", HostPort: 8428, ContainerPort: 8428}},
				Mounts:      []*agentv1.Mount{{Type: agentv1.Mount_TYPE_VOLUME, Source: "syncloud-victoriametrics", Target: "/storage"}},
				NetworkMode: Network, System: true,
			}
		}, peers: standbyStores,
	},
	{
		TaskID: "sys-victorialogs", Name: "VictoriaLogs", Description: "Central log store (§9.2)",
		spec: func(Config) *agentv1.TaskSpec {
			return &agentv1.TaskSpec{
				TaskId: "sys-victorialogs", Name: "syncloud-victorialogs", Image: ImageVictoriaLogs,
				Command:     []string{"-storageDataPath=/vlogs", "-retentionPeriod=7d", "-httpListenAddr=:9428"},
				Ports:       []*agentv1.PortBinding{{HostIp: "127.0.0.1", HostPort: 9428, ContainerPort: 9428}},
				Mounts:      []*agentv1.Mount{{Type: agentv1.Mount_TYPE_VOLUME, Source: "syncloud-victorialogs", Target: "/vlogs"}},
				NetworkMode: Network, System: true,
			}
		}, peers: standbyStores,
	},
}

// Traefik runs in host networking so it can bind the public ports directly and
// reach the controller on loopback and containers on any local network.
func traefikSpec(c Config) *agentv1.TaskSpec {
	return &agentv1.TaskSpec{
		TaskId: "sys-traefik", Name: "syncloud-traefik", Image: ImageTraefik,
		Command: traefik.WithStatic(append([]string{
			"--global.checkNewVersion=false",
			"--global.sendAnonymousUsage=false",
			"--entrypoints.web.address=" + c.HTTPAddr,
			"--entrypoints.websecure.address=" + c.HTTPSAddr,
			"--entrypoints.websecure.http.tls=true",
			"--entrypoints.admin.address=" + c.AdminAddr,
			"--entrypoints.registry.address=" + RegistryEntrypointAddr,
			"--entrypoints.registry.http.tls=true",
			"--entrypoints.registry.proxyProtocol.trustedIPs=127.0.0.1/32",
			"--entrypoints.registry.transport.respondingTimeouts.readTimeout=" + traefik.RegistryReadTimeout,
			"--ping=true",
			"--ping.entrypoint=admin",
			"--metrics.prometheus=true",
			"--metrics.prometheus.entrypoint=admin",
			"--metrics.prometheus.addRoutersLabels=true",
			"--metrics.prometheus.addServicesLabels=true",
			// Finer than the default 0.1/0.3/1.2/5s, so millisecond latencies
			// do not all read as ~50ms.
			"--metrics.prometheus.buckets=0.002,0.005,0.01,0.025,0.05,0.1,0.25,0.5,1,2.5,5,10",
			"--providers.http.endpoint=" + c.ControllerURL + "/internal/traefik/config",
			"--providers.http.pollInterval=2s",
			fmt.Sprintf("--providers.http.headers.%s=%s", TraefikTokenHeader, c.TraefikToken),
			"--accesslog=true",
			"--accesslog.format=json",
		}, traefik.Entrypoints(c.DatabaseEntrypoints)...), c.TraefikSettings),
		NetworkMode: "host",
		System:      true,
	}
}

// portsSpec is the Traefik of the users' public ports (nil: none open).
func portsSpec(c Config) *agentv1.TaskSpec {
	if len(c.PortEntrypoints) == 0 {
		return nil
	}
	return &agentv1.TaskSpec{
		TaskId: traefik.PortsTaskID, Name: "syncloud-ports", Image: ImageTraefik,
		Command: traefik.PortsCommand(c.PortEntrypoints, c.ControllerURL+"/internal/traefik/config?ports=1",
			TraefikTokenHeader, c.TraefikToken, c.TraefikSettings),
		NetworkMode: "host",
		System:      true,
	}
}

// registrySpec runs the registry in host networking on loopback, like
// Traefik, so its notification webhook reaches the controller's loopback API.
func registrySpec(c Config) *agentv1.TaskSpec {
	notify, _ := json.Marshal([]map[string]any{{
		"name": "syncloud", "url": c.ControllerURL + RegistryEventsPath,
		"headers": map[string][]string{TraefikTokenHeader: {c.TraefikToken}},
		"timeout": "3s", "threshold": 5, "backoff": "10s",
	}})
	spec := registryTask(c, "sys-registry", "syncloud-registry", RegistryAddr, RegistryDebugAddr, c.RegistryS3)
	spec.Env["REGISTRY_NOTIFICATIONS_ENDPOINTS"] = string(notify)
	if c.RegistryReadOnly {
		spec.Env["REGISTRY_STORAGE_MAINTENANCE_READONLY"] = `{"enabled": true}`
	}
	if replicatedRegistry(c) {
		// A push may reach several of them: they check each other's upload
		// state with one secret.
		mac := hmac.New(sha256.New, []byte(c.TraefikToken))
		mac.Write([]byte("registry-http-secret"))
		spec.Env["REGISTRY_HTTP_SECRET"] = hex.EncodeToString(mac.Sum(nil))
	}
	return spec
}

// registryCopySpec is the temporary registry images are copied into while
// the registry switches storage. It has the same token auth but sends no
// notifications, so copies are not recorded as pushes.
func registryCopySpec(c Config) *agentv1.TaskSpec {
	if c.RegistryCopy == nil {
		return nil
	}
	return registryTask(c, RegistryCopyTaskID, "syncloud-registry-copy", RegistryCopyAddr, RegistryCopyDebugAddr, c.RegistryCopy.S3)
}

// registryTask is a registry on loopback with token auth, keeping images
// in s3 or (nil) the local volume. The volume stays mounted on S3 too, so
// it can be emptied after the images moved out of it.
func registryTask(c Config, id, name, addr, debugAddr string, s3 *RegistryS3) *agentv1.TaskSpec {
	env := map[string]string{
		"REGISTRY_HTTP_ADDR":                 addr,
		"REGISTRY_HTTP_DEBUG_ADDR":           debugAddr,
		"REGISTRY_STORAGE_DELETE_ENABLED":    "true",
		"REGISTRY_AUTH_TOKEN_REALM":          c.RegistryRealm,
		"REGISTRY_AUTH_TOKEN_SERVICE":        "syncloud-registry",
		"REGISTRY_AUTH_TOKEN_ISSUER":         "syncloud",
		"REGISTRY_AUTH_TOKEN_ROOTCERTBUNDLE": "/etc/syncloud/registry-token.crt",
		"REGISTRY_LOG_LEVEL":                 "info",
		"OTEL_TRACES_EXPORTER":               "none",
		// The image's default tests the storage every 10 seconds: on S3
		// that is about 260,000 billed requests a month for nothing.
		"REGISTRY_HEALTH_STORAGEDRIVER_ENABLED": "false",
	}
	if s3 != nil {
		region := s3.Region
		if region == "" {
			region = "us-east-1" // the driver requires one; most S3-compatible stores ignore it
		}
		env["REGISTRY_STORAGE"] = "s3"
		env["REGISTRY_STORAGE_S3_REGIONENDPOINT"] = s3.URL
		env["REGISTRY_STORAGE_S3_REGION"] = region
		env["REGISTRY_STORAGE_S3_ACCESSKEY"] = s3.AccessKeyID
		env["REGISTRY_STORAGE_S3_SECRETKEY"] = s3.SecretAccessKey
		env["REGISTRY_STORAGE_S3_BUCKET"] = s3.Bucket
		env["REGISTRY_STORAGE_S3_FORCEPATHSTYLE"] = fmt.Sprint(s3.PathStyle)
		env["REGISTRY_STORAGE_S3_SECURE"] = fmt.Sprint(strings.HasPrefix(s3.URL, "https://"))
		if s3.Prefix != "" {
			env["REGISTRY_STORAGE_S3_ROOTDIRECTORY"] = "/" + s3.Prefix
		}
	}
	if c.Drill {
		env["REGISTRY_STORAGE_MAINTENANCE_READONLY"] = `{"enabled": true}`
		env["REGISTRY_STORAGE_MAINTENANCE_UPLOADPURGING"] = `{"enabled": false}`
	}
	return &agentv1.TaskSpec{
		TaskId: id, Name: name, Image: ImageRegistry, Env: env,
		Mounts: []*agentv1.Mount{
			{Type: agentv1.Mount_TYPE_VOLUME, Source: "syncloud-registry", Target: "/var/lib/registry"},
			{Type: agentv1.Mount_TYPE_BIND, Source: c.RegistryTokenCert, Target: "/etc/syncloud/registry-token.crt", ReadOnly: true},
		},
		NetworkMode: "host", System: true,
	}
}

// RegistryEventsPath receives the registry's notifications (authenticated
// with TraefikToken in TraefikTokenHeader).
const RegistryEventsPath = "/internal/registry/events"

// TraefikTokenHeader carries Config.TraefikToken on config polls.
const TraefikTokenHeader = edgecache.TokenHeader

// Specs returns every system task spec for this release.
func Specs(c Config) []*agentv1.TaskSpec {
	out := make([]*agentv1.TaskSpec, 0, len(Components))
	for _, comp := range Components {
		if s := comp.spec(c); s != nil {
			out = append(out, s)
		}
	}
	return out
}

// PeerSpecs returns the system tasks the other control servers run. They are
// the leader's own specs, so that a takeover restarts none of them.
func PeerSpecs(c Config) []*agentv1.TaskSpec {
	var out []*agentv1.TaskSpec
	for _, comp := range Components {
		if comp.peers != nil && comp.peers(c) {
			if s := comp.spec(c); s != nil {
				out = append(out, s)
			}
		}
	}
	return out
}

// gitServerSpec runs Forgejo in host networking on loopback: Traefik serves
// it at git.<base-domain>, the controller provisions it directly. Its
// configuration is rewritten from the environment on every start, so a new
// domain only needs a restart. Sign-up is closed: accounts are created by
// its administrator (shown on Settings → Platform).
func gitServerSpec(c Config) *agentv1.TaskSpec {
	g := c.GitServer
	if g == nil {
		return nil
	}
	host, port, _ := strings.Cut(GitServerAddr, ":")
	domain := "localhost"
	if u, err := url.Parse(g.RootURL); err == nil && u.Hostname() != "" {
		domain = u.Hostname()
	}
	spec := &agentv1.TaskSpec{
		TaskId: GitServerTaskID, Name: "syncloud-git", Image: ImageForgejo,
		Env: map[string]string{
			"GITEA__server__HTTP_ADDR":             host,
			"GITEA__server__HTTP_PORT":             port,
			"GITEA__server__ROOT_URL":              g.RootURL,
			"GITEA__server__DOMAIN":                domain,
			"GITEA__server__DISABLE_SSH":           "true",
			"GITEA__server__START_SSH_SERVER":      "false",
			"GITEA__database__DB_TYPE":             "sqlite3",
			"GITEA__security__INSTALL_LOCK":        "true",
			"GITEA__security__SECRET_KEY":          g.SecretKey,
			"GITEA__security__INTERNAL_TOKEN":      g.InternalToken,
			"GITEA__service__DISABLE_REGISTRATION": "true",
			"GITEA__service__REQUIRE_SIGNIN_VIEW":  "false",
			"GITEA__webhook__ALLOWED_HOST_LIST":    "*",
			"GITEA__repository__DEFAULT_BRANCH":    "main",
			"GITEA__repository__DEFAULT_PRIVATE":   "private",
			"GITEA__actions__ENABLED":              "false",
			"GITEA__log__LEVEL":                    "Warn",
			"GITEA__default__APP_NAME":             "SynCloud Git",
		},
		Mounts:      []*agentv1.Mount{{Type: agentv1.Mount_TYPE_VOLUME, Source: "syncloud-git", Target: "/var/lib/gitea"}},
		NetworkMode: "host", System: true,
	}
	if c.Drill {
		// No mirror pushes and no webhooks to the outside.
		spec.Env["GITEA__mirror__ENABLED"] = "false"
		spec.Env["GITEA__webhook__ALLOWED_HOST_LIST"] = "loopback"
	}
	if g.Frozen {
		spec.Env["SYNCLOUD_FROZEN"] = "1"
	}
	if g.CADir != "" {
		// Go reads every PEM file in SSL_CERT_DIR (system roots stay trusted).
		spec.Env["SSL_CERT_DIR"] = "/etc/ssl/certs:/etc/syncloud/ca"
		spec.Mounts = append(spec.Mounts, &agentv1.Mount{Type: agentv1.Mount_TYPE_BIND, Source: g.CADir, Target: "/etc/syncloud/ca", ReadOnly: true})
	}
	return spec
}
