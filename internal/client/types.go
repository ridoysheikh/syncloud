package client

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Types mirror the OpenAPI schemas (internal/api/openapi.json).

type SystemStatus struct {
	Version       string `json:"version"`
	SetupRequired bool   `json:"setupRequired"`
	BaseDomain    string `json:"baseDomain"`
}

type User struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	IsRoot    bool      `json:"isRoot"`
	CreatedAt time.Time `json:"createdAt"`
}

type AccessKey struct {
	ID              string     `json:"id"`
	Description     string     `json:"description"`
	CreatedAt       time.Time  `json:"createdAt"`
	LastUsedAt      *time.Time `json:"lastUsedAt"`
	LastUsedIP      string     `json:"lastUsedIp"`
	SecretAccessKey string     `json:"secretAccessKey,omitempty"`
}

type Token struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"createdAt"`
	ExpiresAt  *time.Time `json:"expiresAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
	LastUsedIP string     `json:"lastUsedIp"`
	Token      string     `json:"token,omitempty"`
}

type list[T any] struct {
	Items []T `json:"items"`
}

func (c *Client) SystemStatus(ctx context.Context) (SystemStatus, error) {
	var out SystemStatus
	return out, c.Do(ctx, "GET", "/api/v1/system/status", nil, &out)
}

func (c *Client) Whoami(ctx context.Context) (User, error) {
	var out User
	return out, c.Do(ctx, "GET", "/api/v1/auth/me", nil, &out)
}

func (c *Client) ListAccessKeys(ctx context.Context) ([]AccessKey, error) {
	var out list[AccessKey]
	return out.Items, c.Do(ctx, "GET", "/api/v1/iam/access-keys", nil, &out)
}

func (c *Client) CreateAccessKey(ctx context.Context, description string) (AccessKey, error) {
	var out AccessKey
	return out, c.Do(ctx, "POST", "/api/v1/iam/access-keys", map[string]string{"description": description}, &out)
}

func (c *Client) DeleteAccessKey(ctx context.Context, id string) error {
	return c.Do(ctx, "DELETE", "/api/v1/iam/access-keys/"+id, nil, nil)
}

func (c *Client) ListTokens(ctx context.Context) ([]Token, error) {
	var out list[Token]
	return out.Items, c.Do(ctx, "GET", "/api/v1/iam/tokens", nil, &out)
}

func (c *Client) CreateToken(ctx context.Context, name string, expiresInDays int) (Token, error) {
	var out Token
	return out, c.Do(ctx, "POST", "/api/v1/iam/tokens", map[string]any{"name": name, "expiresInDays": expiresInDays}, &out)
}

func (c *Client) DeleteToken(ctx context.Context, id string) error {
	return c.Do(ctx, "DELETE", "/api/v1/iam/tokens/"+id, nil, nil)
}

type NodeInfo struct {
	Hostname      string `json:"hostname"`
	OS            string `json:"os"`
	Kernel        string `json:"kernel"`
	Arch          string `json:"arch"`
	CPUCores      int    `json:"cpuCores"`
	MemoryBytes   uint64 `json:"memoryBytes"`
	DiskBytes     uint64 `json:"diskBytes"`
	DockerVersion string `json:"dockerVersion"`
	AgentVersion  string `json:"agentVersion"`
}

type NodeMetrics struct {
	CPUPercent       float64 `json:"cpuPercent"`
	MemoryUsedBytes  uint64  `json:"memoryUsedBytes"`
	MemoryTotalBytes uint64  `json:"memoryTotalBytes"`
	DiskUsedBytes    uint64  `json:"diskUsedBytes"`
	DiskTotalBytes   uint64  `json:"diskTotalBytes"`
	Load1            float64 `json:"load1"`
	Load5            float64 `json:"load5"`
	Load15           float64 `json:"load15"`
	NetRxBytes       uint64  `json:"netRxBytes"`
	NetTxBytes       uint64  `json:"netTxBytes"`
	UptimeSeconds    int64   `json:"uptimeSeconds"`
}

type Node struct {
	ID         string       `json:"id"`
	Name       string       `json:"name"`
	Status     string       `json:"status"`
	StatusAt   time.Time    `json:"statusAt"`
	Connected  bool         `json:"connected"`
	LastSeenAt *time.Time   `json:"lastSeenAt"`
	CreatedAt  time.Time    `json:"createdAt"`
	Info       NodeInfo     `json:"info"`
	Metrics    *NodeMetrics `json:"metrics"`
	// Schedulable allows new tasks on the node.
	Schedulable bool `json:"schedulable"`
	Draining    bool `json:"draining"`
	// Region and Zone are where the node is; PlaceByHand what was set on it.
	Region      string    `json:"region"`
	Zone        string    `json:"zone"`
	PlaceByHand NodePlace `json:"placeByHand"`
}

// NodePlace is a region and zone ("" when unknown).
type NodePlace struct {
	Region string `json:"region"`
	Zone   string `json:"zone"`
}

// PlaceSuggestion proposes labels for a node.
type PlaceSuggestion struct {
	NodeID string `json:"nodeId"`
	Name   string `json:"name"`
	Region string `json:"region"`
	Zone   string `json:"zone"`
}

func (c *Client) SetNodeLabels(ctx context.Context, id string, p NodePlace) (Node, error) {
	var out Node
	return out, c.Do(ctx, "PUT", "/api/v1/nodes/"+url.PathEscape(id)+"/labels", p, &out)
}

func (c *Client) SuggestNodePlaces(ctx context.Context) ([]PlaceSuggestion, error) {
	var out struct {
		Items []PlaceSuggestion `json:"items"`
	}
	return out.Items, c.Do(ctx, "GET", "/api/v1/nodes/place-suggestions", nil, &out)
}

func (c *Client) DrainNode(ctx context.Context, id string) (Node, error) {
	var out Node
	return out, c.Do(ctx, "POST", "/api/v1/nodes/"+url.PathEscape(id)+"/drain", nil, &out)
}

type JoinToken struct {
	ID          string    `json:"id"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"createdAt"`
	ExpiresAt   time.Time `json:"expiresAt"`
	SingleUse   bool      `json:"singleUse"`
	Uses        int       `json:"uses"`
	Token       string    `json:"token,omitempty"`
	Command     string    `json:"command,omitempty"`
}

type JoinRequest struct {
	Token string `json:"token"`
	Name  string `json:"name"`
	CSR   string `json:"csr"`
}

type JoinResponse struct {
	NodeID         string `json:"nodeId"`
	Name           string `json:"name"`
	Certificate    string `json:"certificate"`
	CACertificate  string `json:"caCertificate"`
	GatewayAddress string `json:"gatewayAddress"`
	// Gateways lists the addresses to reach the gateway at, in order.
	Gateways []GatewayEndpoint `json:"gateways,omitempty"`
}

// GatewayEndpoint is one way to reach the agent gateway; with ServerName
// set it goes through Traefik (agent.<domain>:443).
type GatewayEndpoint struct {
	Address    string `json:"address"`
	ServerName string `json:"serverName,omitempty"`
}

// JoinNode needs no credentials: the join token authorizes it.
func (c *Client) JoinNode(ctx context.Context, req JoinRequest) (JoinResponse, error) {
	var out JoinResponse
	return out, c.Do(ctx, "POST", "/api/v1/nodes/join", req, &out)
}

func (c *Client) ListNodes(ctx context.Context) ([]Node, error) {
	var out list[Node]
	return out.Items, c.Do(ctx, "GET", "/api/v1/nodes", nil, &out)
}

// DeleteNode removes a node; force also removes a project's only load
// balancer (that project goes back to the controller).
func (c *Client) DeleteNode(ctx context.Context, id string, force bool) error {
	q := ""
	if force {
		q = "?force=true"
	}
	return c.Do(ctx, "DELETE", "/api/v1/nodes/"+url.PathEscape(id)+q, nil, nil)
}

func (c *Client) ListJoinTokens(ctx context.Context) ([]JoinToken, error) {
	var out list[JoinToken]
	return out.Items, c.Do(ctx, "GET", "/api/v1/nodes/join-tokens", nil, &out)
}

func (c *Client) CreateJoinToken(ctx context.Context, description string, ttlMinutes int, singleUse bool) (JoinToken, error) {
	var out JoinToken
	return out, c.Do(ctx, "POST", "/api/v1/nodes/join-tokens",
		map[string]any{"description": description, "ttlMinutes": ttlMinutes, "singleUse": singleUse}, &out)
}

func (c *Client) DeleteJoinToken(ctx context.Context, id string) error {
	return c.Do(ctx, "DELETE", "/api/v1/nodes/join-tokens/"+id, nil, nil)
}

type SystemTask struct {
	TaskID      string     `json:"taskId"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Image       string     `json:"image"`
	Node        string     `json:"node"`
	State       string     `json:"state"`
	Health      string     `json:"health"`
	Error       string     `json:"error"`
	ContainerID string     `json:"containerId"`
	StartedAt   *time.Time `json:"startedAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

func (c *Client) ListSystemTasks(ctx context.Context) ([]SystemTask, error) {
	var out list[SystemTask]
	return out.Items, c.Do(ctx, "GET", "/api/v1/system/tasks", nil, &out)
}

type DomainSettings struct {
	BaseDomain    string   `json:"baseDomain"`
	DashboardURL  string   `json:"dashboardUrl"`
	RegistryHost  string   `json:"registryHost"`
	PublicIP      string   `json:"publicIp"`
	PublicIPError string   `json:"publicIpError"`
	Suggestions   []string `json:"suggestions"`
	ACME          struct {
		Enabled      bool   `json:"enabled"`
		DirectoryURL string `json:"directoryUrl"`
		Email        string `json:"email"`
	} `json:"acme"`
	Warnings []string `json:"warnings"`
}

func (c *Client) GetDomainSettings(ctx context.Context) (DomainSettings, error) {
	var out DomainSettings
	return out, c.Do(ctx, "GET", "/api/v1/settings/domain", nil, &out)
}

func (c *Client) SetBaseDomain(ctx context.Context, baseDomain string) (DomainSettings, error) {
	var out DomainSettings
	return out, c.Do(ctx, "PUT", "/api/v1/settings/domain", map[string]string{"baseDomain": baseDomain}, &out)
}

type Certificate struct {
	Host          string     `json:"host"`
	Issuer        string     `json:"issuer"`
	Status        string     `json:"status"`
	NotAfter      time.Time  `json:"notAfter"`
	LastError     string     `json:"lastError"`
	Failures      int        `json:"failures"`
	NextAttemptAt *time.Time `json:"nextAttemptAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
	// Phase 28 (additive): the key, what it covers and whether somebody asked for it.
	ID      string   `json:"id"`
	Names   []string `json:"names"`
	Managed bool     `json:"managed"`
}

func (c *Client) ListCertificates(ctx context.Context) ([]Certificate, error) {
	var out list[Certificate]
	return out.Items, c.Do(ctx, "GET", "/api/v1/certificates", nil, &out)
}

func (c *Client) RenewCertificate(ctx context.Context, host string) error {
	return c.Do(ctx, "POST", "/api/v1/certificates/"+url.PathEscape(host)+"/renew", nil, nil)
}

type BackupConfig struct {
	Endpoint        string `json:"endpoint"`
	Region          string `json:"region"`
	Bucket          string `json:"bucket"`
	Prefix          string `json:"prefix"`
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey,omitempty"`
	IntervalMinutes int    `json:"intervalMinutes"`
	Retain          int    `json:"retain"`
	RetainDays      int    `json:"retainDays,omitempty"`
}

type BackupSettings struct {
	Configured bool          `json:"configured"`
	Config     *BackupConfig `json:"config"`
	Status     struct {
		LastRunAt     *time.Time `json:"lastRunAt"`
		LastSuccessAt *time.Time `json:"lastSuccessAt"`
		LastError     string     `json:"lastError"`
		LastObject    string     `json:"lastObject"`
		LastSize      int64      `json:"lastSize"`
	} `json:"status"`
}

type BackupObject struct {
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"createdAt"`
}

func (c *Client) GetBackupConfig(ctx context.Context) (BackupSettings, error) {
	var out BackupSettings
	return out, c.Do(ctx, "GET", "/api/v1/backups/config", nil, &out)
}

func (c *Client) SetBackupConfig(ctx context.Context, cfg BackupConfig) (BackupSettings, error) {
	var out BackupSettings
	return out, c.Do(ctx, "PUT", "/api/v1/backups/config", cfg, &out)
}

func (c *Client) DisableBackups(ctx context.Context) error {
	return c.Do(ctx, "DELETE", "/api/v1/backups/config", nil, nil)
}

func (c *Client) ListBackups(ctx context.Context) ([]BackupObject, error) {
	var out list[BackupObject]
	return out.Items, c.Do(ctx, "GET", "/api/v1/backups", nil, &out)
}

func (c *Client) RunBackup(ctx context.Context) (BackupObject, error) {
	var out BackupObject
	return out, c.Do(ctx, "POST", "/api/v1/backups", nil, &out)
}

// SMTP is the platform mail server (Phase 20a).
type SMTP struct {
	Configured  bool   `json:"configured,omitempty"`
	Host        string `json:"host"`
	Port        int    `json:"port,omitempty"`
	Security    string `json:"security,omitempty"`
	Username    string `json:"username,omitempty"`
	Password    string `json:"password,omitempty"`
	HasPassword bool   `json:"hasPassword,omitempty"`
	From        string `json:"from"`
	FromName    string `json:"fromName,omitempty"`
}

func (c *Client) GetSMTP(ctx context.Context) (SMTP, error) {
	var out SMTP
	return out, c.Do(ctx, "GET", "/api/v1/settings/smtp", nil, &out)
}

func (c *Client) SetSMTP(ctx context.Context, in SMTP) (SMTP, error) {
	var out SMTP
	body := map[string]any{"host": in.Host, "port": in.Port, "security": in.Security, "username": in.Username, "password": in.Password, "from": in.From, "fromName": in.FromName}
	return out, c.Do(ctx, "PUT", "/api/v1/settings/smtp", body, &out)
}

func (c *Client) DeleteSMTP(ctx context.Context) error {
	return c.Do(ctx, "DELETE", "/api/v1/settings/smtp", nil, nil)
}

// TestSMTP sends a test email; sendErr is the server's answer when it failed.
func (c *Client) TestSMTP(ctx context.Context, to string) (sendErr string, err error) {
	var out struct {
		Sent  bool   `json:"sent"`
		Error string `json:"error"`
	}
	err = c.Do(ctx, "POST", "/api/v1/settings/smtp/test", map[string]string{"to": to}, &out)
	return out.Error, err
}

// Branding is the workspace name, title and logo (Phase 21).
type Branding struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	HasLogo bool   `json:"hasLogo"`
	Version string `json:"version"`
}

func (c *Client) GetBranding(ctx context.Context) (Branding, error) {
	var out Branding
	return out, c.Do(ctx, "GET", "/api/v1/branding", nil, &out)
}

func (c *Client) SetBranding(ctx context.Context, name, title string) (Branding, error) {
	var out Branding
	return out, c.Do(ctx, "PUT", "/api/v1/branding", map[string]string{"name": name, "title": title}, &out)
}

// SetBrandingLogo uploads a PNG, JPEG or WebP image.
func (c *Client) SetBrandingLogo(ctx context.Context, image []byte) (Branding, error) {
	var out Branding
	return out, c.Do(ctx, "PUT", "/api/v1/branding/logo", map[string]string{"logo": base64.StdEncoding.EncodeToString(image)}, &out)
}

func (c *Client) DeleteBrandingLogo(ctx context.Context) (Branding, error) {
	var out Branding
	return out, c.Do(ctx, "DELETE", "/api/v1/branding/logo", nil, &out)
}

type MeshPeer struct {
	NodeID        string     `json:"nodeId"`
	Name          string     `json:"name"`
	Endpoint      string     `json:"endpoint"`
	LastHandshake *time.Time `json:"lastHandshake"`
	RxBytes       uint64     `json:"rxBytes"`
	TxBytes       uint64     `json:"txBytes"`
	RTTMillis     float64    `json:"rttMs"`
}

type MeshNode struct {
	NodeID     string     `json:"nodeId"`
	Name       string     `json:"name"`
	Address    string     `json:"address"`
	Subnet     string     `json:"subnet"`
	Endpoint   string     `json:"endpoint"`
	PublicKey  string     `json:"publicKey"`
	Mode       string     `json:"mode"`
	Generation uint64     `json:"generation"`
	AppliedGen uint64     `json:"appliedGeneration"`
	Error      string     `json:"error"`
	Peers      []MeshPeer `json:"peers"`
}

type Mesh struct {
	MeshCIDR      string     `json:"meshCidr"`
	ContainerCIDR string     `json:"containerCidr"`
	ServiceCIDR   string     `json:"serviceCidr"`
	Items         []MeshNode `json:"items"`
}

func (c *Client) GetMesh(ctx context.Context) (Mesh, error) {
	var out Mesh
	return out, c.Do(ctx, "GET", "/api/v1/network/mesh", nil, &out)
}

type FirewallRule struct {
	ID          string   `json:"id,omitempty"`
	Protocol    string   `json:"protocol"`
	Ports       string   `json:"ports"`
	Sources     []string `json:"sources"`
	Description string   `json:"description"`
}

type FirewallPolicy struct {
	ID          string         `json:"id,omitempty"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Targets     []string       `json:"targets"`
	Rules       []FirewallRule `json:"rules"`
	UpdatedAt   time.Time      `json:"updatedAt,omitzero"`
}

type EffectiveFirewall struct {
	Enabled        bool           `json:"enabled"`
	Rules          []FirewallRule `json:"rules"`
	ClusterSources []string       `json:"clusterSources"`
	Ruleset        string         `json:"ruleset"`
}

func (c *Client) ListFirewallPolicies(ctx context.Context) ([]FirewallPolicy, error) {
	var out list[FirewallPolicy]
	return out.Items, c.Do(ctx, "GET", "/api/v1/firewall/policies", nil, &out)
}

func (c *Client) CreateFirewallPolicy(ctx context.Context, p FirewallPolicy) (FirewallPolicy, error) {
	var out FirewallPolicy
	return out, c.Do(ctx, "POST", "/api/v1/firewall/policies", p, &out)
}

func (c *Client) UpdateFirewallPolicy(ctx context.Context, id string, p FirewallPolicy) (FirewallPolicy, error) {
	var out FirewallPolicy
	return out, c.Do(ctx, "PUT", "/api/v1/firewall/policies/"+url.PathEscape(id), p, &out)
}

func (c *Client) DeleteFirewallPolicy(ctx context.Context, id string) error {
	return c.Do(ctx, "DELETE", "/api/v1/firewall/policies/"+url.PathEscape(id), nil, nil)
}

func (c *Client) EffectiveFirewall(ctx context.Context, nodeID string) (EffectiveFirewall, error) {
	var out EffectiveFirewall
	return out, c.Do(ctx, "GET", "/api/v1/firewall/nodes/"+url.PathEscape(nodeID)+"/effective", nil, &out)
}

type Project struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Description    string    `json:"description"`
	Nodes          []string  `json:"nodes"` // allowed nodes; empty = any
	Environments   []string  `json:"environments"`
	RollbackWindow int       `json:"rollbackWindow"`
	HomeRegion     string    `json:"homeRegion"`
	CreatedAt      time.Time `json:"createdAt"`
	// IngressNodes serve the project's public traffic (empty = the controller).
	IngressNodes []string `json:"ingressNodes"`
}

// IngressMove is a project's ingress change in progress.
type IngressMove struct {
	From           []string  `json:"from"` // empty = the controller
	FromController bool      `json:"fromController"`
	Moved          []string  `json:"moved"`
	StartedAt      time.Time `json:"startedAt"`
}

// ProjectIngress is who serves a project's public traffic.
type ProjectIngress struct {
	Project string `json:"project"`
	Nodes   []struct {
		Name    string `json:"name"`
		Address string `json:"address"`
		State   string `json:"state"`
	} `json:"nodes"`
	Targets []string     `json:"targets"`
	Base    string       `json:"base"`
	Move    *IngressMove `json:"move"`
	Pending []string     `json:"pending"`
}

func (c *Client) GetProjectIngress(ctx context.Context, project string) (ProjectIngress, error) {
	var out ProjectIngress
	return out, c.Do(ctx, "GET", "/api/v1/projects/"+url.PathEscape(project)+"/ingress", nil, &out)
}

// SetProjectIngress chooses a project's load-balancer nodes (empty = the controller).
func (c *Client) SetProjectIngress(ctx context.Context, project string, nodes []string) (ProjectIngress, error) {
	if nodes == nil {
		nodes = []string{}
	}
	var out ProjectIngress
	return out, c.Do(ctx, "PUT", "/api/v1/projects/"+url.PathEscape(project)+"/ingress", map[string]any{"nodes": nodes}, &out)
}

// CutOverProjectIngress ends a project's ingress move now.
func (c *Client) CutOverProjectIngress(ctx context.Context, project string) (ProjectIngress, error) {
	var out ProjectIngress
	return out, c.Do(ctx, "POST", "/api/v1/projects/"+url.PathEscape(project)+"/ingress/cut-over", nil, &out)
}

// SetProjectNodes limits the nodes a project's workloads run on (empty = any).
func (c *Client) SetProjectNodes(ctx context.Context, project string, nodes []string) (Project, error) {
	if nodes == nil {
		nodes = []string{}
	}
	var out Project
	return out, c.Do(ctx, "PUT", "/api/v1/projects/"+url.PathEscape(project)+"/nodes", map[string]any{"nodes": nodes}, &out)
}

type Environment struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"createdAt"`
	AutoDeploy bool      `json:"autoDeploy"`
	Lock       *struct {
		Reason string    `json:"reason"`
		By     string    `json:"by"`
		At     time.Time `json:"at"`
	} `json:"lock"`
	Deleting bool `json:"deleting"`
}

type ServicePort struct {
	Name      string `json:"name,omitempty"`
	Container int    `json:"container"`
	Protocol  string `json:"protocol,omitempty"`
	End       int    `json:"end,omitempty"`    // the range container–end (node IP ports)
	NodeIP    bool   `json:"nodeIP,omitempty"` // published on the node's own IP
	// HostPort is the number on the node's IP when it differs.
	HostPort int `json:"hostPort,omitempty"`
}

type ServiceSpec struct {
	Image     string            `json:"image"`
	Command   []string          `json:"command,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Ports     []ServicePort     `json:"ports,omitempty"`
	Resources struct {
		CPU         float64 `json:"cpu,omitempty"`
		Memory      int     `json:"memory,omitempty"`
		CPUMode     string  `json:"cpuMode,omitempty"`    // "" (shared) | "reserved"
		MemoryMode  string  `json:"memoryMode,omitempty"` // "" (shared) | "reserved"
		CPULimit    float64 `json:"cpuLimit,omitempty"`
		MemoryLimit int     `json:"memoryLimit,omitempty"`
	} `json:"resources"`
	Placement struct {
		Strategy string `json:"strategy,omitempty"`
	} `json:"placement"`
	Health       *HealthCheck   `json:"health,omitempty"`
	Deployment   map[string]any `json:"deployment,omitempty"`
	DesiredCount *int           `json:"desiredCount,omitempty"`
}

type HealthCheck struct {
	Type        string   `json:"type"`
	Path        string   `json:"path,omitempty"`
	Port        string   `json:"port,omitempty"`
	Command     []string `json:"command,omitempty"`
	Interval    int      `json:"interval,omitempty"`
	Timeout     int      `json:"timeout,omitempty"`
	Retries     int      `json:"retries,omitempty"`
	StartPeriod int      `json:"startPeriod,omitempty"`
}

type Deployment struct {
	ID           string     `json:"id"`
	Service      string     `json:"service"`
	Environment  string     `json:"environment"`
	FromRevision int        `json:"fromRevision"`
	ToRevision   int        `json:"toRevision"`
	Status       string     `json:"status"`
	FailedTasks  int        `json:"failedTasks"`
	Message      string     `json:"message"`
	StartedAt    time.Time  `json:"startedAt"`
	FinishedAt   *time.Time `json:"finishedAt"`
	Trigger      string     `json:"trigger"`
	Actor        string     `json:"actor"`
	ActorName    string     `json:"actorName"`
	Image        string     `json:"image"`
	Commit       *struct {
		SHA string `json:"sha"`
		Ref string `json:"ref"`
	} `json:"commit"`
	Changes []DeploymentChange `json:"changes"`
	Hooks   []struct {
		RunID   string `json:"runId"`
		Trigger string `json:"trigger"`
		Status  string `json:"status"`
	} `json:"hooks"`
}

// DeploymentChange is one difference between the two revisions.
type DeploymentChange struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// DeploymentDetail is one deployment with its timeline and hook runs.
type DeploymentDetail struct {
	Deployment
	Events []struct {
		At      time.Time `json:"at"`
		Kind    string    `json:"kind"`
		Level   string    `json:"level"`
		Node    string    `json:"node"`
		TaskID  string    `json:"taskId"`
		Message string    `json:"message"`
	} `json:"events"`
	Runs []JobRun `json:"runs"`
}

// UpdateProject changes a project's description, rollback window and home
// region (nil leaves a field unchanged).
func (c *Client) UpdateProject(ctx context.Context, project string, description *string, rollbackWindow *int, homeRegion *string) (Project, error) {
	body := map[string]any{}
	if homeRegion != nil {
		body["homeRegion"] = *homeRegion
	}
	if description != nil {
		body["description"] = *description
	}
	if rollbackWindow != nil {
		body["rollbackWindow"] = *rollbackWindow
	}
	var out Project
	return out, c.Do(ctx, "PUT", "/api/v1/projects/"+url.PathEscape(project), body, &out)
}

func (c *Client) ServiceDeployments(ctx context.Context, project, env, name string) ([]Deployment, error) {
	var out list[Deployment]
	return out.Items, c.Do(ctx, "GET", svcPath(project, env, name)+"/deployments", nil, &out)
}

func (c *Client) GetDeployment(ctx context.Context, project, env, name, id string) (DeploymentDetail, error) {
	var out DeploymentDetail
	return out, c.Do(ctx, "GET", svcPath(project, env, name)+"/deployments/"+url.PathEscape(id), nil, &out)
}

func (c *Client) CancelDeployment(ctx context.Context, project, env, name, id string) (Service, error) {
	var out Service
	return out, c.Do(ctx, "POST", svcPath(project, env, name)+"/deployments/"+url.PathEscape(id)+"/cancel", nil, &out)
}

func (c *Client) RedeployService(ctx context.Context, project, env, name string, runHooks bool) (Service, error) {
	var out Service
	return out, c.Do(ctx, "POST", svcPath(project, env, name)+"/redeploy", map[string]bool{"runHooks": runHooks}, &out)
}

// ProjectDeployments lists a project's deployments; env, service and status
// narrow it when set.
func (c *Client) ProjectDeployments(ctx context.Context, project, env, service, status string) ([]Deployment, error) {
	q := url.Values{}
	for k, v := range map[string]string{"environment": env, "service": service, "status": status} {
		if v != "" {
			q.Set(k, v)
		}
	}
	path := "/api/v1/projects/" + url.PathEscape(project) + "/deployments"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out list[Deployment]
	return out.Items, c.Do(ctx, "GET", path, nil, &out)
}

type Service struct {
	ID           string      `json:"id"`
	Project      string      `json:"project"`
	Environment  string      `json:"environment"`
	Name         string      `json:"name"`
	Revision     int         `json:"revision"`
	DesiredCount int         `json:"desiredCount"`
	Running      int         `json:"running"`
	Pending      int         `json:"pending"`
	Status       string      `json:"status"`
	Deleting     bool        `json:"deleting"`
	Spec         ServiceSpec `json:"spec"`
	Endpoints    []string    `json:"endpoints"`
	VIP          string      `json:"vip"`
	DNSName      string      `json:"dnsName"`
	Deployment   *Deployment `json:"deployment"`
	CreatedAt    time.Time   `json:"createdAt"`
	UpdatedAt    time.Time   `json:"updatedAt"`
}

type Task struct {
	ID          string     `json:"id"`
	ServiceID   string     `json:"serviceId"`
	Project     string     `json:"project"`
	Environment string     `json:"environment"`
	Service     string     `json:"service"`
	Revision    int        `json:"revision"`
	NodeID      string     `json:"nodeId"`
	Node        string     `json:"node"`
	Desired     string     `json:"desired"`
	State       string     `json:"state"`
	IP          string     `json:"ip"`
	ContainerID string     `json:"containerId"`
	Health      string     `json:"health"`
	ExitCode    int        `json:"exitCode"`
	Error       string     `json:"error"`
	CreatedAt   time.Time  `json:"createdAt"`
	StartedAt   *time.Time `json:"startedAt"`
	FinishedAt  *time.Time `json:"finishedAt"`
}

type Revision struct {
	Revision  int         `json:"revision"`
	Current   bool        `json:"current"`
	Spec      ServiceSpec `json:"spec"`
	CreatedAt time.Time   `json:"createdAt"`
	CreatedBy string      `json:"createdBy"`
}

func svcPath(project, env, name string) string {
	return "/api/v1/projects/" + url.PathEscape(project) + "/environments/" + url.PathEscape(env) + "/services/" + url.PathEscape(name)
}

func (c *Client) ListProjects(ctx context.Context) ([]Project, error) {
	var out list[Project]
	return out.Items, c.Do(ctx, "GET", "/api/v1/projects", nil, &out)
}

func (c *Client) CreateProject(ctx context.Context, name, description, environment string) (Project, error) {
	var out Project
	return out, c.Do(ctx, "POST", "/api/v1/projects", map[string]string{"name": name, "description": description, "environment": environment}, &out)
}

// DeleteProject deletes a project; with everything its services go first
// (pending: the project goes after them).
func (c *Client) DeleteProject(ctx context.Context, name string, everything bool) (pending bool, err error) {
	var out struct {
		Deleting bool `json:"deleting"`
	}
	q := ""
	if everything {
		q = "?force=true"
	}
	return out.Deleting, c.Do(ctx, "DELETE", "/api/v1/projects/"+url.PathEscape(name)+q, nil, &out)
}

func (c *Client) ListEnvironments(ctx context.Context, project string) ([]Environment, error) {
	var out list[Environment]
	return out.Items, c.Do(ctx, "GET", "/api/v1/projects/"+url.PathEscape(project)+"/environments", nil, &out)
}

func (c *Client) CreateEnvironment(ctx context.Context, project, name string) (Environment, error) {
	var out Environment
	return out, c.Do(ctx, "POST", "/api/v1/projects/"+url.PathEscape(project)+"/environments", map[string]string{"name": name}, &out)
}

// DeleteEnvironment deletes an environment, with its services when
// everything is set (pending: it goes after them).
func (c *Client) DeleteEnvironment(ctx context.Context, project, name string, everything bool) (pending bool, err error) {
	var out struct {
		Deleting bool `json:"deleting"`
	}
	q := ""
	if everything {
		q = "?force=true"
	}
	return out.Deleting, c.Do(ctx, "DELETE", "/api/v1/projects/"+url.PathEscape(project)+"/environments/"+url.PathEscape(name)+q, nil, &out)
}

// CloneEnvironment creates an environment as a copy of another.
func (c *Client) CloneEnvironment(ctx context.Context, project, name, from string, start bool) (services, jobs []string, err error) {
	var out struct {
		Services []string `json:"services"`
		Jobs     []string `json:"jobs"`
	}
	err = c.Do(ctx, "POST", "/api/v1/projects/"+url.PathEscape(project)+"/environments",
		map[string]any{"name": name, "cloneFrom": from, "startServices": start}, &out)
	return out.Services, out.Jobs, err
}

// EnvironmentPolicy changes an environment's auto-deploy switch and deploy
// lock; nil fields keep their value.
type EnvironmentPolicy struct {
	AutoDeploy *bool   `json:"autoDeploy,omitempty"`
	Locked     *bool   `json:"locked,omitempty"`
	Reason     *string `json:"reason,omitempty"`
}

func (c *Client) SetEnvironmentPolicy(ctx context.Context, project, env string, in EnvironmentPolicy) (Environment, error) {
	var out Environment
	return out, c.Do(ctx, "PUT", "/api/v1/projects/"+url.PathEscape(project)+"/environments/"+url.PathEscape(env)+"/policy", in, &out)
}

// SharedVariables returns an environment's shared variables.
func (c *Client) SharedVariables(ctx context.Context, project, env string) (map[string]string, error) {
	var out struct {
		Variables map[string]string `json:"variables"`
	}
	return out.Variables, c.Do(ctx, "GET", "/api/v1/projects/"+url.PathEscape(project)+"/environments/"+url.PathEscape(env)+"/variables", nil, &out)
}

// SetSharedVariables replaces them and returns the redeployed services.
func (c *Client) SetSharedVariables(ctx context.Context, project, env string, vars map[string]string) ([]string, error) {
	var out struct {
		Redeployed []string `json:"redeployed"`
	}
	return out.Redeployed, c.Do(ctx, "PUT", "/api/v1/projects/"+url.PathEscape(project)+"/environments/"+url.PathEscape(env)+"/variables",
		map[string]any{"variables": vars}, &out)
}

func (c *Client) ListServices(ctx context.Context, project, env string) ([]Service, error) {
	var out list[Service]
	if project == "" {
		return out.Items, c.Do(ctx, "GET", "/api/v1/services", nil, &out)
	}
	return out.Items, c.Do(ctx, "GET", "/api/v1/projects/"+url.PathEscape(project)+"/environments/"+url.PathEscape(env)+"/services", nil, &out)
}

func (c *Client) GetService(ctx context.Context, project, env, name string) (Service, error) {
	var out Service
	return out, c.Do(ctx, "GET", svcPath(project, env, name), nil, &out)
}

// ApplyService sends spec (a ServiceSpec, or a document as the user wrote it,
// so that no field is lost to this client's types).
func (c *Client) ApplyService(ctx context.Context, project, env, name string, spec any) (Service, error) {
	var out Service
	return out, c.Do(ctx, "PUT", svcPath(project, env, name), spec, &out)
}

func (c *Client) DeleteService(ctx context.Context, project, env, name string) error {
	return c.Do(ctx, "DELETE", svcPath(project, env, name), nil, nil)
}

func (c *Client) ScaleService(ctx context.Context, project, env, name string, desired int) (Service, error) {
	var out Service
	return out, c.Do(ctx, "POST", svcPath(project, env, name)+"/scale", map[string]int{"desiredCount": desired}, &out)
}

func (c *Client) RollbackService(ctx context.Context, project, env, name string, revision int, runHooks bool) (Service, error) {
	var out Service
	return out, c.Do(ctx, "POST", svcPath(project, env, name)+"/rollback", map[string]any{"revision": revision, "runHooks": runHooks}, &out)
}

func (c *Client) ServiceTasks(ctx context.Context, project, env, name string) ([]Task, error) {
	var out list[Task]
	return out.Items, c.Do(ctx, "GET", svcPath(project, env, name)+"/tasks", nil, &out)
}

func (c *Client) ServiceRevisions(ctx context.Context, project, env, name string) ([]Revision, error) {
	var out list[Revision]
	return out.Items, c.Do(ctx, "GET", svcPath(project, env, name)+"/revisions", nil, &out)
}

func (c *Client) ListTasks(ctx context.Context) ([]Task, error) {
	var out list[Task]
	return out.Items, c.Do(ctx, "GET", "/api/v1/tasks", nil, &out)
}

func (c *Client) RestartTask(ctx context.Context, id string) error {
	return c.Do(ctx, "POST", "/api/v1/tasks/"+url.PathEscape(id)+"/restart", nil, nil)
}

func (c *Client) SetNodeSchedulable(ctx context.Context, id string, on bool) (Node, error) {
	var out Node
	return out, c.Do(ctx, "PUT", "/api/v1/nodes/"+url.PathEscape(id)+"/schedulable", map[string]bool{"schedulable": on}, &out)
}

type LogLine struct {
	Time        time.Time `json:"time"`
	Project     string    `json:"project"`
	Environment string    `json:"environment"`
	Service     string    `json:"service"`
	TaskID      string    `json:"taskId"`
	Revision    string    `json:"revision"`
	Node        string    `json:"node"`
	Stream      string    `json:"stream"`
	Level       string    `json:"level"`
	Message     string    `json:"message"`
	// Fields of request lines (stream "access").
	Fields map[string]string `json:"fields,omitempty"`
}

// LogQuery selects log lines; empty fields match everything.
type LogQuery struct {
	Project, Environment, Service, Task, Node, Text string
	Since                                           string // e.g. "1h"
	Limit                                           int
	// Stream "access" selects request lines, which take Status ("5xx") and Client.
	Stream, Status, Client string
}

func (q LogQuery) values() url.Values {
	v := url.Values{}
	for k, val := range map[string]string{"project": q.Project, "environment": q.Environment, "service": q.Service, "task": q.Task, "node": q.Node, "q": q.Text, "since": q.Since,
		"stream": q.Stream, "status": q.Status, "client": q.Client} {
		if val != "" {
			v.Set(k, val)
		}
	}
	if q.Limit > 0 {
		v.Set("limit", fmt.Sprint(q.Limit))
	}
	return v
}

func (c *Client) QueryLogs(ctx context.Context, q LogQuery) ([]LogLine, error) {
	var out list[LogLine]
	return out.Items, c.Do(ctx, "GET", "/api/v1/logs?"+q.values().Encode(), nil, &out)
}

// TailLogs calls fn for every new line until ctx ends or the stream breaks.
func (c *Client) TailLogs(ctx context.Context, q LogQuery, fn func(LogLine)) error {
	q.Since, q.Limit = "", 0
	body, err := c.Stream(ctx, "/api/v1/logs/tail?"+q.values().Encode())
	if err != nil {
		return err
	}
	defer body.Close()
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var l LogLine
		if json.Unmarshal([]byte(data), &l) == nil {
			fn(l)
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return sc.Err()
}

type DomainCheck struct {
	Host      string   `json:"host"`
	Expected  string   `json:"expected"`
	Addresses []string `json:"addresses"`
	Ready     bool     `json:"ready"`
	Record    string   `json:"record"`
}

type ServiceDomain struct {
	ID          string      `json:"id"`
	Host        string      `json:"host"`
	Path        string      `json:"path"`
	Port        string      `json:"port"`
	StripPrefix bool        `json:"stripPrefix"`
	RedirectTo  string      `json:"redirectTo"`
	CreatedAt   time.Time   `json:"createdAt"`
	DNS         DomainCheck `json:"dns"`
}

func (c *Client) ListServiceDomains(ctx context.Context, project, env, name string) ([]ServiceDomain, error) {
	var out list[ServiceDomain]
	return out.Items, c.Do(ctx, "GET", svcPath(project, env, name)+"/domains", nil, &out)
}

// DomainOptions are a custom domain's path prefix, prefix stripping and
// redirect (Phase 15c).
type DomainOptions struct {
	Path        string `json:"path,omitempty"`
	StripPrefix bool   `json:"stripPrefix,omitempty"`
	RedirectTo  string `json:"redirectTo,omitempty"`
}

func (c *Client) AddServiceDomain(ctx context.Context, project, env, name, host, port string, opts DomainOptions) (DomainCheck, error) {
	var out struct {
		DNS DomainCheck `json:"dns"`
	}
	body := map[string]any{"host": host, "port": port, "path": opts.Path, "stripPrefix": opts.StripPrefix, "redirectTo": opts.RedirectTo}
	return out.DNS, c.Do(ctx, "POST", svcPath(project, env, name)+"/domains", body, &out)
}

// PortRoute is how one port of a service is reached.
type PortRoute struct {
	Port       string   `json:"port"`
	Container  int      `json:"container"`
	Protocol   string   `json:"protocol"`
	Generated  bool     `json:"generated"`
	Label      string   `json:"label"`
	Host       string   `json:"host"`
	Public     bool     `json:"public"`
	PublicPort int      `json:"publicPort"`
	Address    string   `json:"address"`
	Allow      []string `json:"allow"`
	// PortMode is auto (from the range) or chosen; ProxyProtocol and TLS
	// are a tcp port's options (Phase 26).
	PortMode      string `json:"portMode"`
	ProxyProtocol bool   `json:"proxyProtocol"`
	TLS           string `json:"tls"`
	// NodeIP: opened on the nodes running the service, on HostPort, at
	// Addresses; Allow limits who the nodes' firewalls let in.
	HostPort  int      `json:"hostPort,omitempty"`
	NodeIP    bool     `json:"nodeIP,omitempty"`
	Addresses []string `json:"addresses,omitempty"`
}

// RoutingInput changes one port's routing; nil fields keep their value.
type RoutingInput struct {
	Generated *bool    `json:"generated,omitempty"`
	Label     *string  `json:"label,omitempty"`
	Public    *bool    `json:"public,omitempty"`
	Allow     []string `json:"allow,omitempty"`
	// PublicPort chooses the public port (0: an automatic one).
	PublicPort    *int    `json:"publicPort,omitempty"`
	ProxyProtocol *bool   `json:"proxyProtocol,omitempty"`
	TLS           *string `json:"tls,omitempty"` // none | terminate
}

func (c *Client) GetRouting(ctx context.Context, project, env, name string) ([]PortRoute, error) {
	var out list[PortRoute]
	return out.Items, c.Do(ctx, "GET", svcPath(project, env, name)+"/routing", nil, &out)
}

func (c *Client) SetRouting(ctx context.Context, project, env, name string, ports map[string]RoutingInput) ([]PortRoute, error) {
	var out list[PortRoute]
	return out.Items, c.Do(ctx, "PUT", svcPath(project, env, name)+"/routing", map[string]any{"ports": ports}, &out)
}

// ProjectAddress is one way into a project's service.
type ProjectAddress struct {
	Kind        string       `json:"kind"`
	Service     string       `json:"service"`
	Environment string       `json:"environment"`
	Port        string       `json:"port"`
	Protocol    string       `json:"protocol"`
	Address     string       `json:"address"`
	RedirectTo  string       `json:"redirectTo"`
	Allow       []string     `json:"allow"`
	DNS         *DomainCheck `json:"dns"`
	Certificate *struct {
		Issuer string `json:"issuer"`
		Status string `json:"status"`
	} `json:"certificate"`
}

func (c *Client) ProjectAddresses(ctx context.Context, project, env string) ([]ProjectAddress, error) {
	var out list[ProjectAddress]
	return out.Items, c.Do(ctx, "GET", "/api/v1/projects/"+url.PathEscape(project)+"/addresses?environment="+url.QueryEscape(env), nil, &out)
}

func (c *Client) RemoveServiceDomain(ctx context.Context, project, env, name, host string) error {
	return c.Do(ctx, "DELETE", svcPath(project, env, name)+"/domains/"+url.PathEscape(host), nil, nil)
}

func (c *Client) CheckDomain(ctx context.Context, host string) (DomainCheck, error) {
	var out DomainCheck
	return out, c.Do(ctx, "GET", "/api/v1/domains/check?host="+url.QueryEscape(host), nil, &out)
}

type JobRun struct {
	ID          string     `json:"id"`
	Job         string     `json:"job"`
	Project     string     `json:"project"`
	Environment string     `json:"environment"`
	Service     string     `json:"service"`
	Revision    int        `json:"revision"`
	Trigger     string     `json:"trigger"`
	Attempt     int        `json:"attempt"`
	Status      string     `json:"status"`
	Node        string     `json:"node"`
	ExitCode    *int       `json:"exitCode"`
	Message     string     `json:"message"`
	Command     []string   `json:"command"`
	CreatedAt   time.Time  `json:"createdAt"`
	StartedAt   *time.Time `json:"startedAt"`
	FinishedAt  *time.Time `json:"finishedAt"`
}

type Job struct {
	ID          string         `json:"id"`
	Project     string         `json:"project"`
	Environment string         `json:"environment"`
	Name        string         `json:"name"`
	Spec        map[string]any `json:"spec"`
	NextRunAt   *time.Time     `json:"nextRunAt"`
	LastRun     *JobRun        `json:"lastRun"`
}

func jobPath(project, env, name string) string {
	return "/api/v1/projects/" + url.PathEscape(project) + "/environments/" + url.PathEscape(env) + "/jobs/" + url.PathEscape(name)
}

func (c *Client) ListJobs(ctx context.Context, project, env string) ([]Job, error) {
	var out list[Job]
	if project == "" {
		return out.Items, c.Do(ctx, "GET", "/api/v1/jobs", nil, &out)
	}
	return out.Items, c.Do(ctx, "GET", "/api/v1/projects/"+url.PathEscape(project)+"/environments/"+url.PathEscape(env)+"/jobs", nil, &out)
}

func (c *Client) GetJob(ctx context.Context, project, env, name string) (Job, error) {
	var out Job
	return out, c.Do(ctx, "GET", jobPath(project, env, name), nil, &out)
}

func (c *Client) ApplyJob(ctx context.Context, project, env, name string, spec map[string]any) (Job, error) {
	var out Job
	return out, c.Do(ctx, "PUT", jobPath(project, env, name), spec, &out)
}

func (c *Client) DeleteJob(ctx context.Context, project, env, name string) error {
	return c.Do(ctx, "DELETE", jobPath(project, env, name), nil, nil)
}

func (c *Client) RunJob(ctx context.Context, project, env, name string, command []string) (JobRun, error) {
	var out JobRun
	return out, c.Do(ctx, "POST", jobPath(project, env, name)+"/runs", map[string]any{"command": command}, &out)
}

func (c *Client) JobRuns(ctx context.Context, project, env, name string) ([]JobRun, error) {
	var out list[JobRun]
	return out.Items, c.Do(ctx, "GET", jobPath(project, env, name)+"/runs", nil, &out)
}

func (c *Client) RunService(ctx context.Context, project, env, service string, command []string) (JobRun, error) {
	var out JobRun
	return out, c.Do(ctx, "POST", svcPath(project, env, service)+"/run", map[string]any{"command": command}, &out)
}

func (c *Client) GetRun(ctx context.Context, id string) (JobRun, error) {
	var out JobRun
	return out, c.Do(ctx, "GET", "/api/v1/runs/"+url.PathEscape(id), nil, &out)
}

func (c *Client) CancelRun(ctx context.Context, id string) error {
	return c.Do(ctx, "POST", "/api/v1/runs/"+url.PathEscape(id)+"/cancel", nil, nil)
}

type Incident struct {
	ID          string     `json:"id"`
	ServiceID   string     `json:"serviceId"`
	Project     string     `json:"project"`
	Environment string     `json:"environment"`
	Service     string     `json:"service"`
	State       string     `json:"state"`
	Cause       string     `json:"cause"`
	OpenedAt    time.Time  `json:"openedAt"`
	ClosedAt    *time.Time `json:"closedAt"`
}

type ServiceHealth struct {
	ServiceID   string   `json:"serviceId"`
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	Service     string   `json:"service"`
	State       string   `json:"state"`
	Reason      string   `json:"reason"`
	Serving     int      `json:"serving"`
	Desired     int      `json:"desired"`
	Uptime24h   *float64 `json:"uptime24h"`
	Uptime7d    *float64 `json:"uptime7d"`
	LastCheck   *struct {
		OK        bool    `json:"ok"`
		Status    int     `json:"status"`
		LatencyMs float64 `json:"latencyMs"`
		Error     string  `json:"error"`
	} `json:"lastCheck"`
	Incident *Incident `json:"incident"`
}

func (c *Client) ServiceHealth(ctx context.Context) ([]ServiceHealth, error) {
	var out list[ServiceHealth]
	return out.Items, c.Do(ctx, "GET", "/api/v1/health/services", nil, &out)
}

func (c *Client) Incidents(ctx context.Context, openOnly bool) ([]Incident, error) {
	var out list[Incident]
	q := ""
	if openOnly {
		q = "?open=1"
	}
	return out.Items, c.Do(ctx, "GET", "/api/v1/health/incidents"+q, nil, &out)
}

type Repository struct {
	Name         string     `json:"name"`
	Tags         int        `json:"tags"`
	Lifecycle    bool       `json:"lifecycle"`
	Pulls        int        `json:"pulls"`
	LastPushedAt *time.Time `json:"lastPushedAt"`
	LastPulledAt *time.Time `json:"lastPulledAt"`
}

type Image struct {
	Tag          string     `json:"tag"`
	Digest       string     `json:"digest"`
	SizeBytes    int64      `json:"sizeBytes"`
	Platforms    []string   `json:"platforms"`
	Created      *time.Time `json:"created"`
	PushedAt     *time.Time `json:"pushedAt"`
	UniqueBytes  int64      `json:"uniqueBytes"`
	Cache        bool       `json:"cache"`
	Pulls        int        `json:"pulls"`
	LastPulledAt *time.Time `json:"lastPulledAt"`
	InUseBy      []struct {
		Project     string `json:"project"`
		Environment string `json:"environment"`
		Service     string `json:"service"`
	} `json:"inUseBy"`
	BuiltFrom *struct {
		ID  string `json:"id"`
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"builtFrom"`
}

type RegistryEvent struct {
	At         time.Time `json:"at"`
	Action     string    `json:"action"`
	Repository string    `json:"repository"`
	Tag        string    `json:"tag"`
	Digest     string    `json:"digest"`
	Actor      string    `json:"actor"`
	Addr       string    `json:"addr"`
}

func (c *Client) ListRegistryEvents(ctx context.Context, repo string, limit int) ([]RegistryEvent, error) {
	var out list[RegistryEvent]
	q := url.Values{"limit": {fmt.Sprint(limit)}}
	if repo != "" {
		q.Set("repository", repo)
	}
	return out.Items, c.Do(ctx, "GET", "/api/v1/registry/events?"+q.Encode(), nil, &out)
}

// RegistryInfo is the registry's address and how to push to it.
type RegistryInfo struct {
	Host        string `json:"host"`
	Alias       string `json:"alias"`
	Login       string `json:"login"`
	SelfSigned  bool   `json:"selfSigned,omitempty"`
	Certificate string `json:"certificate,omitempty"`
	Trust       string `json:"trust,omitempty"`
}

func (c *Client) RegistryInfo(ctx context.Context) (RegistryInfo, error) {
	var out RegistryInfo
	return out, c.Do(ctx, "GET", "/api/v1/registry/info", nil, &out)
}

func (c *Client) ListRepositories(ctx context.Context) ([]Repository, error) {
	var out list[Repository]
	return out.Items, c.Do(ctx, "GET", "/api/v1/registry/repositories", nil, &out)
}

func (c *Client) ListImages(ctx context.Context, repo string) ([]Image, error) {
	var out list[Image]
	return out.Items, c.Do(ctx, "GET", "/api/v1/registry/images?repository="+url.QueryEscape(repo), nil, &out)
}

func (c *Client) DeleteImage(ctx context.Context, repo, tag string, force bool) error {
	q := url.Values{"repository": {repo}, "tag": {tag}}
	if force {
		q.Set("force", "1")
	}
	return c.Do(ctx, "DELETE", "/api/v1/registry/images?"+q.Encode(), nil, nil)
}

// DeleteRepository deletes every tag of a repository.
func (c *Client) DeleteRepository(ctx context.Context, repo string, force bool) error {
	q := url.Values{"repository": {repo}}
	if force {
		q.Set("force", "1")
	}
	return c.Do(ctx, "DELETE", "/api/v1/registry/repositories?"+q.Encode(), nil, nil)
}

// RegistryRepoUsage is what one repository holds in the registry's storage.
type RegistryRepoUsage struct {
	Name        string `json:"name"`
	System      bool   `json:"system"`
	Images      int    `json:"images"`
	Tags        int    `json:"tags"`
	Bytes       int64  `json:"bytes"`
	UniqueBytes int64  `json:"uniqueBytes"`
	SharedBytes int64  `json:"sharedBytes"`
	CacheBytes  int64  `json:"cacheBytes"`
}

// RegistryUsage is where the registry's storage goes.
type RegistryUsage struct {
	Repositories      []RegistryRepoUsage `json:"repositories"`
	ReferencedBytes   int64               `json:"referencedBytes"`
	CacheBytes        int64               `json:"cacheBytes"`
	StorageBytes      *int64              `json:"storageBytes"`
	UnreferencedBytes *int64              `json:"unreferencedBytes"`
	MeasuredAt        time.Time           `json:"measuredAt"`
}

func (c *Client) RegistryUsage(ctx context.Context, refresh bool) (RegistryUsage, error) {
	var out RegistryUsage
	q := ""
	if refresh {
		q = "?refresh=1"
	}
	return out, c.Do(ctx, "GET", "/api/v1/registry/usage"+q, nil, &out)
}

// ImageDetails describes one tag in depth.
type ImageDetails struct {
	Tag        string     `json:"tag"`
	Digest     string     `json:"digest"`
	SizeBytes  int64      `json:"sizeBytes"`
	TotalBytes int64      `json:"totalBytes"`
	Platforms  []string   `json:"platforms"`
	Platform   string     `json:"platform"`
	Created    *time.Time `json:"created"`
	Layers     []struct {
		Digest  string `json:"digest"`
		Size    int64  `json:"size"`
		Command string `json:"command"`
	} `json:"layers"`
	Entrypoint []string          `json:"entrypoint"`
	Cmd        []string          `json:"cmd"`
	WorkingDir string            `json:"workingDir"`
	User       string            `json:"user"`
	Ports      []string          `json:"ports"`
	EnvNames   []string          `json:"envNames"`
	Labels     map[string]string `json:"labels"`
}

func (c *Client) ImageDetails(ctx context.Context, repo, tag string) (ImageDetails, error) {
	var out ImageDetails
	return out, c.Do(ctx, "GET", "/api/v1/registry/images/details?"+url.Values{"repository": {repo}, "tag": {tag}}.Encode(), nil, &out)
}

// TagImage gives the image from (a tag of repo) the tag tag.
func (c *Client) TagImage(ctx context.Context, repo, from, tag string) error {
	return c.Do(ctx, "POST", "/api/v1/registry/images/tag?"+url.Values{"repository": {repo}}.Encode(), map[string]string{"from": from, "tag": tag}, nil)
}

type GitSource struct {
	URL           string            `json:"url"`
	Branch        string            `json:"branch"`
	Tags          string            `json:"tags,omitempty"`
	Paths         []string          `json:"paths,omitempty"`
	Builder       string            `json:"builder,omitempty"`
	Dockerfile    string            `json:"dockerfile"`
	Context       string            `json:"context"`
	Token         string            `json:"token,omitempty"`
	HasToken      bool              `json:"hasToken"`
	AutoDeploy    *bool             `json:"autoDeploy,omitempty"`
	PollSeconds   int               `json:"pollSeconds,omitempty"`
	WebhookPath   string            `json:"webhookPath,omitempty"`
	WebhookSecret string            `json:"webhookSecret,omitempty"`
	LastSHA       string            `json:"lastSha,omitempty"`
	LastCheckedAt *time.Time        `json:"lastCheckedAt,omitempty"`
	LastError     string            `json:"lastError,omitempty"`
	Refs          map[string]string `json:"refs,omitempty"`
	Connection    string            `json:"connection,omitempty"`
	Repo          string            `json:"repo,omitempty"`
	Webhook       string            `json:"webhook,omitempty"`
	HookError     string            `json:"hookError,omitempty"`
}

type Build struct {
	ID          string     `json:"id"`
	ServiceID   string     `json:"serviceId"`
	Project     string     `json:"project"`
	Environment string     `json:"environment"`
	Service     string     `json:"service"`
	SHA         string     `json:"sha"`
	Ref         string     `json:"ref"`
	Trigger     string     `json:"trigger"`
	Status      string     `json:"status"`
	Image       string     `json:"image"`
	RunID       string     `json:"runId"`
	Message     string     `json:"message"`
	Deployed    bool       `json:"deployed"`
	BaseSHA     string     `json:"baseSha"`
	CreatedAt   time.Time  `json:"createdAt"`
	StartedAt   *time.Time `json:"startedAt"`
	FinishedAt  *time.Time `json:"finishedAt"`
}

// GitSourceSummary is a Git source with the service it builds.
type GitSourceSummary struct {
	GitSource
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
}

func (c *Client) ListGitSources(ctx context.Context) ([]GitSourceSummary, error) {
	var out list[GitSourceSummary]
	return out.Items, c.Do(ctx, "GET", "/api/v1/git/sources", nil, &out)
}

// BuildSettings are a Git source's command overrides, build variable
// names and after-build checks.
type BuildSettings struct {
	InstallCommand string   `json:"installCommand"`
	BuildCommand   string   `json:"buildCommand"`
	StartCommand   string   `json:"startCommand"`
	PostBuild      []string `json:"postBuild"`
	Variables      []string `json:"variables"`
}

// BuildSettingsInput changes them; a nil variable keeps its stored value.
type BuildSettingsInput struct {
	InstallCommand string             `json:"installCommand"`
	BuildCommand   string             `json:"buildCommand"`
	StartCommand   string             `json:"startCommand"`
	PostBuild      []string           `json:"postBuild"`
	Variables      map[string]*string `json:"variables"`
}

func (c *Client) GetBuildSettings(ctx context.Context, project, env, service string) (BuildSettings, error) {
	var out BuildSettings
	return out, c.Do(ctx, "GET", svcPath(project, env, service)+"/git/build-settings", nil, &out)
}

func (c *Client) SetBuildSettings(ctx context.Context, project, env, service string, in BuildSettingsInput) (BuildSettings, error) {
	var out BuildSettings
	return out, c.Do(ctx, "PUT", svcPath(project, env, service)+"/git/build-settings", in, &out)
}

func (c *Client) GetGitSource(ctx context.Context, project, env, service string) (GitSource, error) {
	var out GitSource
	return out, c.Do(ctx, "GET", svcPath(project, env, service)+"/git", nil, &out)
}

func (c *Client) SetGitSource(ctx context.Context, project, env, service string, src GitSource) (GitSource, error) {
	var out GitSource
	return out, c.Do(ctx, "PUT", svcPath(project, env, service)+"/git", src, &out)
}

func (c *Client) DeleteGitSource(ctx context.Context, project, env, service string) error {
	return c.Do(ctx, "DELETE", svcPath(project, env, service)+"/git", nil, nil)
}

// ListBuilds lists a service's builds, or recent builds everywhere when service is "".
func (c *Client) ListBuilds(ctx context.Context, project, env, service string) ([]Build, error) {
	var out list[Build]
	if service == "" {
		return out.Items, c.Do(ctx, "GET", "/api/v1/builds", nil, &out)
	}
	return out.Items, c.Do(ctx, "GET", svcPath(project, env, service)+"/builds", nil, &out)
}

// StartBuild builds the branch head, or sha when given.
// StartBuild builds the head of ref (a branch or tag; "" = the source's
// branch) or sha.
func (c *Client) StartBuild(ctx context.Context, project, env, service, ref, sha string) (Build, error) {
	var out Build
	return out, c.Do(ctx, "POST", svcPath(project, env, service)+"/builds", map[string]string{"ref": ref, "sha": sha}, &out)
}

func (c *Client) DeployBuild(ctx context.Context, id string) (Build, error) {
	var out Build
	return out, c.Do(ctx, "POST", "/api/v1/builds/"+url.PathEscape(id)+"/deploy", nil, &out)
}

type MetricSeries struct {
	Key    string       `json:"key"`
	Node   string       `json:"node"`
	Points [][2]float64 `json:"points"`
}

type Metrics struct {
	Start  time.Time                 `json:"start"`
	End    time.Time                 `json:"end"`
	Step   int                       `json:"stepSeconds"`
	Charts map[string][]MetricSeries `json:"charts"`
}

// Metrics charts a service (a series per task) or, with service "", a whole
// environment (a series per service). rng is 15m, 1h, 6h, 24h or 7d.
func (c *Client) Metrics(ctx context.Context, project, env, service, rng string) (Metrics, error) {
	var out Metrics
	path := "/api/v1/projects/" + url.PathEscape(project) + "/environments/" + url.PathEscape(env)
	if service != "" {
		path = svcPath(project, env, service)
	}
	return out, c.Do(ctx, "GET", path+"/metrics?range="+url.QueryEscape(rng), nil, &out)
}

// RouteTraffic is one routed service's traffic over the last minutes.
type RouteTraffic struct {
	ServiceID   string  `json:"serviceId"`
	Project     string  `json:"project"`
	Environment string  `json:"environment"`
	Service     string  `json:"service"`
	RPS         float64 `json:"rps"`
	Errors4xx   float64 `json:"errors4xx"`
	Errors5xx   float64 `json:"errors5xx"`
	P50Ms       float64 `json:"p50Ms"`
	P95Ms       float64 `json:"p95Ms"`
	BytesIn     float64 `json:"bytesIn"`
	BytesOut    float64 `json:"bytesOut"`
}

type Traffic struct {
	Metrics
	Routes        []RouteTraffic `json:"routes"`
	WindowSeconds int            `json:"windowSeconds"`
}

// Traffic returns request charts and per-route numbers of everything
// (project ""), an environment (service "") or one service.
func (c *Client) Traffic(ctx context.Context, project, env, service, rng string) (Traffic, error) {
	var out Traffic
	path := "/api/v1/traffic"
	switch {
	case service != "":
		path = svcPath(project, env, service) + "/traffic"
	case project != "":
		path = "/api/v1/projects/" + url.PathEscape(project) + "/environments/" + url.PathEscape(env) + "/traffic"
	}
	return out, c.Do(ctx, "GET", path+"?range="+url.QueryEscape(rng), nil, &out)
}

type TrafficMapTask struct {
	ID       string  `json:"id"`
	Node     string  `json:"node"`
	IP       string  `json:"ip"`
	State    string  `json:"state"`
	Health   string  `json:"health"`
	Revision int     `json:"revision"`
	RPS      float64 `json:"rps"`
}

type TrafficMapRoute struct {
	RouteTraffic
	Hosts []string         `json:"hosts"`
	Tasks []TrafficMapTask `json:"tasks"`
}

func (c *Client) TrafficMap(ctx context.Context) ([]TrafficMapRoute, error) {
	var out struct {
		Routes []TrafficMapRoute `json:"routes"`
	}
	return out.Routes, c.Do(ctx, "GET", "/api/v1/traffic/map", nil, &out)
}

// ScalingPolicy is a target tracking policy (§5.5).
type ScalingPolicy struct {
	Enabled          bool      `json:"enabled"`
	Min              int       `json:"min"`
	Max              int       `json:"max"`
	Metric           string    `json:"metric"`
	Target           float64   `json:"target"`
	ScaleOutCooldown int       `json:"scaleOutCooldown,omitempty"`
	ScaleInCooldown  int       `json:"scaleInCooldown,omitempty"`
	ScaleInChecks    int       `json:"scaleInChecks,omitempty"`
	UpdatedAt        time.Time `json:"updatedAt,omitempty"`
	UpdatedBy        string    `json:"updatedBy,omitempty"`
}

type Autoscaling struct {
	Policy  *ScalingPolicy `json:"policy"`
	Current struct {
		Value       *float64   `json:"value"`
		EvaluatedAt *time.Time `json:"evaluatedAt"`
	} `json:"current"`
	Units map[string]string `json:"units"`
}

type ScalingEvent struct {
	At     time.Time `json:"at"`
	From   int       `json:"from"`
	To     int       `json:"to"`
	Metric string    `json:"metric"`
	Value  *float64  `json:"value"`
	Target float64   `json:"target"`
	Reason string    `json:"reason"`
}

func (c *Client) GetAutoscaling(ctx context.Context, project, env, service string) (Autoscaling, error) {
	var out Autoscaling
	return out, c.Do(ctx, "GET", svcPath(project, env, service)+"/autoscaling", nil, &out)
}

func (c *Client) PutAutoscaling(ctx context.Context, project, env, service string, p ScalingPolicy) (Autoscaling, error) {
	var out Autoscaling
	return out, c.Do(ctx, "PUT", svcPath(project, env, service)+"/autoscaling", p, &out)
}

func (c *Client) DeleteAutoscaling(ctx context.Context, project, env, service string) error {
	return c.Do(ctx, "DELETE", svcPath(project, env, service)+"/autoscaling", nil, nil)
}

func (c *Client) ScalingEvents(ctx context.Context, project, env, service string, limit int) ([]ScalingEvent, error) {
	var out list[ScalingEvent]
	return out.Items, c.Do(ctx, "GET", svcPath(project, env, service)+"/scaling-events?limit="+fmt.Sprint(limit), nil, &out)
}

// AlertChannel is a notification channel (secrets are never returned).
type AlertChannel struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Summary string `json:"summary"`
}

// AlertChannelConfig holds the settings of one channel type.
type AlertChannelConfig struct {
	URL      string   `json:"url,omitempty"`
	BotToken string   `json:"botToken,omitempty"`
	ChatID   string   `json:"chatId,omitempty"`
	SMTPHost string   `json:"smtpHost,omitempty"`
	SMTPPort int      `json:"smtpPort,omitempty"`
	Username string   `json:"username,omitempty"`
	Password string   `json:"password,omitempty"`
	From     string   `json:"from,omitempty"`
	To       []string `json:"to,omitempty"`
}

func (c *Client) ListAlertChannels(ctx context.Context) ([]AlertChannel, error) {
	var out list[AlertChannel]
	return out.Items, c.Do(ctx, "GET", "/api/v1/alerts/channels", nil, &out)
}

// PutAlertChannel creates (id "") or replaces a channel.
func (c *Client) PutAlertChannel(ctx context.Context, id, name, typ string, cfg AlertChannelConfig) (AlertChannel, error) {
	var out AlertChannel
	body := map[string]any{"name": name, "type": typ, "config": cfg}
	if id == "" {
		return out, c.Do(ctx, "POST", "/api/v1/alerts/channels", body, &out)
	}
	return out, c.Do(ctx, "PUT", "/api/v1/alerts/channels/"+url.PathEscape(id), body, &out)
}

func (c *Client) DeleteAlertChannel(ctx context.Context, id string) error {
	return c.Do(ctx, "DELETE", "/api/v1/alerts/channels/"+url.PathEscape(id), nil, nil)
}

func (c *Client) TestAlertChannel(ctx context.Context, id string) error {
	return c.Do(ctx, "POST", "/api/v1/alerts/channels/"+url.PathEscape(id)+"/test", nil, nil)
}

func (c *Client) ListAlertRules(ctx context.Context) ([]map[string]any, error) {
	var out list[map[string]any]
	return out.Items, c.Do(ctx, "GET", "/api/v1/alerts/rules", nil, &out)
}

// PutAlertRule creates (id "") or replaces a rule given as JSON fields.
func (c *Client) PutAlertRule(ctx context.Context, id string, rule map[string]any) (map[string]any, error) {
	var out map[string]any
	if id == "" {
		return out, c.Do(ctx, "POST", "/api/v1/alerts/rules", rule, &out)
	}
	return out, c.Do(ctx, "PUT", "/api/v1/alerts/rules/"+url.PathEscape(id), rule, &out)
}

func (c *Client) DeleteAlertRule(ctx context.Context, id string) error {
	return c.Do(ctx, "DELETE", "/api/v1/alerts/rules/"+url.PathEscape(id), nil, nil)
}

type AlertState struct {
	Rule     string    `json:"rule"`
	Severity string    `json:"severity"`
	Label    string    `json:"label"`
	State    string    `json:"state"`
	Since    time.Time `json:"since"`
	Message  string    `json:"message"`
}

func (c *Client) ActiveAlerts(ctx context.Context) ([]AlertState, error) {
	var out list[AlertState]
	return out.Items, c.Do(ctx, "GET", "/api/v1/alerts/active", nil, &out)
}

type AlertEvent struct {
	Rule     string    `json:"rule"`
	Severity string    `json:"severity"`
	Kind     string    `json:"kind"`
	Label    string    `json:"label"`
	Message  string    `json:"message"`
	Delivery string    `json:"delivery"`
	At       time.Time `json:"at"`
}

func (c *Client) AlertEvents(ctx context.Context, limit int) ([]AlertEvent, error) {
	var out list[AlertEvent]
	return out.Items, c.Do(ctx, "GET", "/api/v1/alerts/events?limit="+fmt.Sprint(limit), nil, &out)
}

type LifecycleRule struct {
	Priority      int    `json:"priority"`
	Description   string `json:"description,omitempty"`
	TagPrefix     string `json:"tagPrefix"`
	KeepLast      int    `json:"keepLast,omitempty"`
	OlderThanDays int    `json:"olderThanDays,omitempty"`
}

type LifecyclePolicy struct {
	Repository string          `json:"repository"`
	Rules      []LifecycleRule `json:"rules"`
	UpdatedAt  time.Time       `json:"updatedAt"`
}

type LifecycleDecision struct {
	Image
	Tags   []string `json:"tags"`
	Names  []string `json:"names"`
	Expire bool     `json:"expire"`
	InUse  bool     `json:"inUse"`
	Rule   int      `json:"rule"`
	Reason string   `json:"reason"`
}

// LifecyclePreview is a dry run of a policy.
type LifecyclePreview struct {
	Images     []LifecycleDecision `json:"images"`
	Expire     int                 `json:"expire"`
	FreesBytes int64               `json:"freesBytes"`
}

type GCRun struct {
	ID             string     `json:"id"`
	Trigger        string     `json:"trigger"`
	Status         string     `json:"status"`
	Expired        int        `json:"expired"`
	ReclaimedBytes int64      `json:"reclaimedBytes"`
	Message        string     `json:"message"`
	StartedAt      time.Time  `json:"startedAt"`
	FinishedAt     *time.Time `json:"finishedAt"`
	Details        []struct {
		Repository string   `json:"repository"`
		Tag        string   `json:"tag"`
		Tags       []string `json:"tags"`
		SizeBytes  int64    `json:"sizeBytes"`
		Reason     string   `json:"reason"`
		Outcome    string   `json:"outcome"`
		Error      string   `json:"error"`
	} `json:"details"`
}

func lifecyclePath(repo string) string {
	return "/api/v1/registry/lifecycle?repository=" + url.QueryEscape(repo)
}

func (c *Client) GetLifecyclePolicy(ctx context.Context, repo string) (LifecyclePolicy, error) {
	var out LifecyclePolicy
	return out, c.Do(ctx, "GET", lifecyclePath(repo), nil, &out)
}

func (c *Client) PutLifecyclePolicy(ctx context.Context, repo string, rules []LifecycleRule) (LifecyclePolicy, error) {
	var out LifecyclePolicy
	return out, c.Do(ctx, "PUT", lifecyclePath(repo), map[string]any{"rules": rules}, &out)
}

func (c *Client) DeleteLifecyclePolicy(ctx context.Context, repo string) error {
	return c.Do(ctx, "DELETE", lifecyclePath(repo), nil, nil)
}

// PreviewLifecyclePolicy is a dry run of rules against a repository.
func (c *Client) PreviewLifecyclePolicy(ctx context.Context, repo string, rules []LifecycleRule) (LifecyclePreview, error) {
	var out LifecyclePreview
	return out, c.Do(ctx, "POST", "/api/v1/registry/lifecycle/preview", map[string]any{"repository": repo, "rules": rules}, &out)
}

func (c *Client) RegistryCleanups(ctx context.Context) ([]GCRun, bool, error) {
	var out struct {
		Items   []GCRun `json:"items"`
		Running bool    `json:"running"`
	}
	return out.Items, out.Running, c.Do(ctx, "GET", "/api/v1/registry/gc", nil, &out)
}

func (c *Client) StartRegistryCleanup(ctx context.Context) (GCRun, error) {
	var out GCRun
	return out, c.Do(ctx, "POST", "/api/v1/registry/gc", nil, &out)
}

// RegistryStorageTarget is where the registry keeps images (Phase 19).
type RegistryStorageTarget struct {
	Driver   string `json:"driver"` // disk | s3
	Endpoint string `json:"endpoint,omitempty"`
	Bucket   string `json:"bucket,omitempty"`
	Prefix   string `json:"prefix,omitempty"`
}

type RegistryStorageSwitch struct {
	From     RegistryStorageTarget `json:"from"`
	To       RegistryStorageTarget `json:"to"`
	State    string                `json:"state"`
	Step     string                `json:"step"`
	Progress struct {
		Repositories     int    `json:"repositories"`
		RepositoriesDone int    `json:"repositoriesDone"`
		Images           int    `json:"images"`
		ImagesDone       int    `json:"imagesDone"`
		Blobs            int    `json:"blobs"`
		Skipped          int    `json:"skipped"`
		Bytes            int64  `json:"bytes"`
		Current          string `json:"current"`
	} `json:"progress"`
	Message   string     `json:"message"`
	Kept      string     `json:"kept"`
	Freed     int64      `json:"freedBytes"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt"`
}

type RegistryStorage struct {
	RegistryStorageTarget
	EndpointName string                 `json:"endpointName"`
	EndpointURL  string                 `json:"endpointUrl"`
	Switch       *RegistryStorageSwitch `json:"switch"`
}

func (c *Client) RegistryStorage(ctx context.Context) (RegistryStorage, error) {
	var out RegistryStorage
	return out, c.Do(ctx, "GET", "/api/v1/registry/storage", nil, &out)
}

// SetRegistryStorage starts switching the registry's storage.
func (c *Client) SetRegistryStorage(ctx context.Context, t RegistryStorageTarget) (RegistryStorage, error) {
	var out RegistryStorage
	return out, c.Do(ctx, "PUT", "/api/v1/registry/storage", t, &out)
}

type UpstreamCredential struct {
	ID        string    `json:"id"`
	Host      string    `json:"host"`
	Username  string    `json:"username"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (c *Client) ListUpstreamCredentials(ctx context.Context) ([]UpstreamCredential, error) {
	var out list[UpstreamCredential]
	return out.Items, c.Do(ctx, "GET", "/api/v1/registry/upstreams", nil, &out)
}

func (c *Client) PutUpstreamCredential(ctx context.Context, host, username, password string) (UpstreamCredential, error) {
	var out UpstreamCredential
	return out, c.Do(ctx, "PUT", "/api/v1/registry/upstreams", map[string]string{"host": host, "username": username, "password": password}, &out)
}

func (c *Client) DeleteUpstreamCredential(ctx context.Context, id string) error {
	return c.Do(ctx, "DELETE", "/api/v1/registry/upstreams/"+url.PathEscape(id), nil, nil)
}

// AutoDeploy is a service's auto-deploy of new pushes of its image.
type AutoDeploy struct {
	Watchable    bool       `json:"watchable"`
	Reason       string     `json:"reason,omitempty"`
	Git          bool       `json:"git"`
	BuiltIn      bool       `json:"builtIn"`
	AutoDeploy   bool       `json:"autoDeploy"`
	PollSeconds  int        `json:"pollSeconds"`
	Webhook      bool       `json:"webhook"`
	CheckedAt    *time.Time `json:"checkedAt"`
	LastDigest   string     `json:"lastDigest"`
	LastError    string     `json:"lastError"`
	LastDeployAt *time.Time `json:"lastDeployAt"`
}

// ImageUpdate is the outcome of a check for a newer push of an image.
type ImageUpdate struct {
	Deployed bool   `json:"deployed"`
	Digest   string `json:"digest"`
	Revision int    `json:"revision"`
	Message  string `json:"message"`
}

func (c *Client) GetAutoDeploy(ctx context.Context, project, env, service string) (AutoDeploy, error) {
	var out AutoDeploy
	return out, c.Do(ctx, "GET", svcPath(project, env, service)+"/auto-deploy", nil, &out)
}

func (c *Client) SetAutoDeploy(ctx context.Context, project, env, service string, on bool, pollSeconds int) (AutoDeploy, error) {
	var out AutoDeploy
	return out, c.Do(ctx, "PUT", svcPath(project, env, service)+"/auto-deploy", map[string]any{"autoDeploy": on, "pollSeconds": pollSeconds}, &out)
}

// CreateDeployWebhook returns the new deploy webhook's path (it holds the secret).
func (c *Client) CreateDeployWebhook(ctx context.Context, project, env, service string) (string, error) {
	var out struct {
		Path string `json:"path"`
	}
	return out.Path, c.Do(ctx, "POST", svcPath(project, env, service)+"/auto-deploy/webhook", nil, &out)
}

func (c *Client) DeleteDeployWebhook(ctx context.Context, project, env, service string) error {
	return c.Do(ctx, "DELETE", svcPath(project, env, service)+"/auto-deploy/webhook", nil, nil)
}

func (c *Client) CheckImage(ctx context.Context, project, env, service string) (ImageUpdate, error) {
	var out ImageUpdate
	return out, c.Do(ctx, "POST", svcPath(project, env, service)+"/auto-deploy/check", nil, &out)
}

// FirewallSSH is the built-in SSH access of every node (Phase 24).
type FirewallSSH struct {
	Ports      []int    `json:"ports"`
	Sources    []string `json:"sources"`
	Rate       int      `json:"rate"`
	Burst      int      `json:"burst"`
	Exempt     []string `json:"exempt"`
	AutoBan    bool     `json:"autoBan"`
	BanMinutes int      `json:"banMinutes"`
}

func (c *Client) GetFirewallSSH(ctx context.Context) (FirewallSSH, error) {
	var out FirewallSSH
	return out, c.Do(ctx, "GET", "/api/v1/firewall/ssh", nil, &out)
}

func (c *Client) SetFirewallSSH(ctx context.Context, s FirewallSSH) (FirewallSSH, error) {
	var out FirewallSSH
	return out, c.Do(ctx, "PUT", "/api/v1/firewall/ssh", s, &out)
}

// FirewallBlock is a source every node's firewall (or one node's) drops.
type FirewallBlock struct {
	ID        string     `json:"id"`
	Source    string     `json:"source"`
	Node      string     `json:"node"`
	Reason    string     `json:"reason"`
	CreatedBy string     `json:"createdBy"`
	Auto      bool       `json:"auto"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt *time.Time `json:"expiresAt"`
}

func (c *Client) ListFirewallBlocks(ctx context.Context, node string) ([]FirewallBlock, error) {
	var out list[FirewallBlock]
	q := ""
	if node != "" {
		q = "?node=" + url.QueryEscape(node)
	}
	return out.Items, c.Do(ctx, "GET", "/api/v1/firewall/blocks"+q, nil, &out)
}

// CreateFirewallBlock blocks a source (minutes 0 = until removed).
func (c *Client) CreateFirewallBlock(ctx context.Context, source, node string, minutes int, reason string, force bool) (FirewallBlock, error) {
	var out FirewallBlock
	return out, c.Do(ctx, "POST", "/api/v1/firewall/blocks", map[string]any{"source": source, "node": node, "minutes": minutes, "reason": reason, "force": force}, &out)
}

func (c *Client) DeleteFirewallBlock(ctx context.Context, id string) error {
	return c.Do(ctx, "DELETE", "/api/v1/firewall/blocks/"+url.PathEscape(id), nil, nil)
}

// NodeFirewall is a node's firewall at a glance.
type NodeFirewall struct {
	Enabled bool   `json:"enabled"`
	Node    string `json:"node"`
	Rules   []struct {
		ID          string   `json:"id"`
		Kind        string   `json:"kind"`
		Protocol    string   `json:"protocol"`
		Ports       string   `json:"ports"`
		Sources     []string `json:"sources"`
		Description string   `json:"description"`
		Packets     uint64   `json:"packets"`
	} `json:"rules"`
	SSHPorts  []int `json:"sshPorts"`
	Listeners []struct {
		Protocol string `json:"protocol"`
		Address  string `json:"address"`
		Port     int    `json:"port"`
		Process  string `json:"process"`
		Verdict  string `json:"verdict"`
		Rule     string `json:"rule"`
	} `json:"listeners"`
	Blocks []FirewallBlock `json:"blocks"`
	Drops  []struct {
		At        time.Time `json:"at"`
		Src       string    `json:"src"`
		Protocol  string    `json:"protocol"`
		Port      int       `json:"port"`
		Packets   uint64    `json:"packets"`
		Direction string    `json:"direction"`
	} `json:"drops"`
}

func (c *Client) GetNodeFirewall(ctx context.Context, nodeID string) (NodeFirewall, error) {
	var out NodeFirewall
	return out, c.Do(ctx, "GET", "/api/v1/nodes/"+url.PathEscape(nodeID)+"/firewall", nil, &out)
}

// ProtectionSpec is a project's traffic protection (Phase 25).
type ProtectionSpec struct {
	Enabled   bool `json:"enabled"`
	RateLimit struct {
		Average int    `json:"average"`
		Burst   int    `json:"burst"`
		Period  string `json:"period"`
	} `json:"rateLimit"`
	ClientIP struct {
		Source string `json:"source"`
		Depth  int    `json:"depth"`
		Header string `json:"header"`
	} `json:"clientIp"`
	MaxConcurrent int      `json:"maxConcurrent"`
	MaxBodyMB     int      `json:"maxBodyMb"`
	Block         []string `json:"block"`
	Bypass        struct {
		IPs       []string `json:"ips"`
		Header    string   `json:"header"`
		HasSecret bool     `json:"hasSecret"`
		Paths     []string `json:"paths"`
	} `json:"bypass"`
	Redis struct {
		DatabaseID string `json:"databaseId"`
	} `json:"redis"`
	Guard struct {
		Rate           int `json:"rate"`
		Burst          int `json:"burst"`
		MaxConnections int `json:"maxConnections"`
		BanMinutes     int `json:"banMinutes"`
	} `json:"guard"`
}

type ProjectProtection struct {
	Project string         `json:"project"`
	Spec    ProtectionSpec `json:"spec"`
	Redis   struct {
		Name     string `json:"name"`
		Health   string `json:"health"`
		Active   bool   `json:"active"`
		Fallback bool   `json:"fallback"`
	} `json:"redis"`
	Valkeys []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Environment string `json:"environment"`
		Health      string `json:"health"`
	} `json:"valkeys"`
	OwnNodes bool `json:"ownNodes"`
	Stats    *struct {
		Limited float64 `json:"limited"`
		Blocked float64 `json:"blocked"`
		Total   float64 `json:"total"`
	} `json:"stats"`
	Secret string `json:"secret"`
}

func (c *Client) GetProjectProtection(ctx context.Context, project string) (ProjectProtection, error) {
	var out ProjectProtection
	return out, c.Do(ctx, "GET", "/api/v1/projects/"+url.PathEscape(project)+"/protection", nil, &out)
}

// SetProjectProtection saves a spec; extra carries secret, generateSecret or clearSecret.
func (c *Client) SetProjectProtection(ctx context.Context, project string, s ProtectionSpec, extra map[string]any) (ProjectProtection, error) {
	body := map[string]any{}
	b, _ := json.Marshal(s)
	_ = json.Unmarshal(b, &body)
	for k, v := range extra {
		body[k] = v
	}
	var out ProjectProtection
	return out, c.Do(ctx, "PUT", "/api/v1/projects/"+url.PathEscape(project)+"/protection", body, &out)
}

func (c *Client) CreateProtectionValkey(ctx context.Context, project, env string) (ProjectProtection, error) {
	var out ProjectProtection
	return out, c.Do(ctx, "POST", "/api/v1/projects/"+url.PathEscape(project)+"/protection/valkey", map[string]any{"environment": env}, &out)
}

// NodeDocker is what Docker holds on a node and who it belongs to.
type NodeDocker struct {
	Node     string `json:"node"`
	NodeName string `json:"nodeName"`
	DiskPath string `json:"diskPath"`
	Pending  int    `json:"pending"`
	Totals   struct {
		ImageBytes      int64 `json:"imageBytes"`
		ContainerBytes  int64 `json:"containerBytes"`
		LogBytes        int64 `json:"logBytes"`
		VolumeBytes     int64 `json:"volumeBytes"`
		BuildCacheBytes int64 `json:"buildCacheBytes"`
		DockerBytes     int64 `json:"dockerBytes"`
		DiskTotalBytes  int64 `json:"diskTotalBytes"`
		DiskUsedBytes   int64 `json:"diskUsedBytes"`
		DiskFreeBytes   int64 `json:"diskFreeBytes"`
		OtherBytes      int64 `json:"otherBytes"`
	} `json:"totals"`
	Reclaimable struct {
		DanglingImages   int64 `json:"danglingImages"`
		UnusedImages     int64 `json:"unusedImages"`
		Containers       int64 `json:"containers"`
		StoppedManaged   int64 `json:"stoppedManaged"`
		AnonymousVolumes int64 `json:"anonymousVolumes"`
		UnusedVolumes    int64 `json:"unusedVolumes"`
		BuildCache       int64 `json:"buildCache"`
	} `json:"reclaimable"`
	Apps []struct {
		Kind           string `json:"kind"`
		Name           string `json:"name"`
		Containers     int    `json:"containers"`
		Running        int    `json:"running"`
		ContainerBytes int64  `json:"containerBytes"`
		VolumeBytes    int64  `json:"volumeBytes"`
		ImageBytes     int64  `json:"imageBytes"`
		Bytes          int64  `json:"bytes"`
	} `json:"apps"`
	Containers []struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		State         string `json:"state"`
		WritableBytes int64  `json:"writableBytes"`
		LogBytes      int64  `json:"logBytes"`
		Managed       bool   `json:"managed"`
	} `json:"containers"`
	Images []struct {
		ID         string   `json:"id"`
		Tags       []string `json:"tags"`
		Bytes      int64    `json:"bytes"`
		Containers int      `json:"containers"`
		Dangling   bool     `json:"dangling"`
	} `json:"images"`
	Volumes []struct {
		Name     string   `json:"name"`
		Bytes    int64    `json:"bytes"`
		RefCount int      `json:"refCount"`
		Apps     []string `json:"apps"`
	} `json:"volumes"`
}

func (c *Client) NodeDocker(ctx context.Context, node string) (NodeDocker, error) {
	var out NodeDocker
	return out, c.Do(ctx, "GET", "/api/v1/nodes/"+url.PathEscape(node)+"/docker", nil, &out)
}

// NodeDockerCleanResult is what a clean did.
type NodeDockerCleanResult struct {
	ReclaimedBytes int64    `json:"reclaimedBytes"`
	Removed        int      `json:"removed"`
	Errors         []string `json:"errors"`
}

// CleanNodeDocker removes the named objects of kind, or prunes the kind.
func (c *Client) CleanNodeDocker(ctx context.Context, node, kind string, ids []string, all bool) (NodeDockerCleanResult, error) {
	var out NodeDockerCleanResult
	return out, c.Do(ctx, "POST", "/api/v1/nodes/"+url.PathEscape(node)+"/docker/clean", map[string]any{"kind": kind, "ids": ids, "all": all}, &out)
}
