package backup

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strings"
)

// Recovery storage (Phase 29b) is where the controller's backups go: a
// registered S3 connection, a bucket and a prefix. Every other kind of data
// is backed up under the same prefix, so the S3 access and the recovery key
// are all a person needs to rebuild the cluster.

// Storage is the recovery storage.
type Storage struct {
	EndpointID string `json:"endpointId"`
	Bucket     string `json:"bucket"`
	Prefix     string `json:"prefix,omitempty"`
}

// Path is where a kind of data lives in the storage, under its prefix.
func (s Storage) Path(parts ...string) string {
	return path.Join(append([]string{s.Prefix}, parts...)...)
}

// Recovery returns the recovery storage: set when backups use a registered
// connection.
func (m *Manager) Recovery() (Storage, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cfg == nil || m.cfg.EndpointID == "" {
		return Storage{}, false
	}
	return Storage{EndpointID: m.cfg.EndpointID, Bucket: m.cfg.Bucket, Prefix: m.cfg.Prefix}, true
}

// recoveryName is the name hand-entered backup keys are registered under.
const recoveryName = "recovery"

// adopt registers hand-entered keys as an S3 connection and returns the
// config using it; with no way to register (Register nil), c unchanged.
func (m *Manager) adopt(ctx context.Context, c Config) (Config, error) {
	if c.EndpointID != "" || m.Register == nil {
		return c, nil
	}
	var taken []string
	if m.Connections != nil {
		conns, err := m.Connections(ctx)
		if err != nil {
			return c, err
		}
		for _, x := range conns {
			taken = append(taken, x.Name)
		}
	}
	name := recoveryName
	for i := 2; slices.Contains(taken, name); i++ {
		name = fmt.Sprintf("%s-%d", recoveryName, i)
	}
	id, err := m.Register(ctx, Creds{Name: name, URL: c.Endpoint, Region: c.Region, AccessKeyID: c.AccessKeyID,
		SecretAccessKey: c.SecretAccessKey, PathStyle: c.PathStyle})
	if err != nil {
		return c, fmt.Errorf("register the backup storage as S3 connection %s: %w", name, err)
	}
	c.EndpointID, c.EndpointName = id, name
	return c, nil
}

// InsideCluster reports whether an S3 address is on this cluster: on a
// node, in its private networks or a service's name. Such storage is lost
// with the cluster.
func InsideCluster(rawURL string, nodeIPs []string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".syncloud.internal") || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	for _, p := range []string{"10.90.0.0/16", "10.91.0.0/16"} { // the mesh and the tasks
		if netip.MustParsePrefix(p).Contains(ip) {
			return true
		}
	}
	if ip.IsLoopback() {
		return true
	}
	return slices.ContainsFunc(nodeIPs, func(n string) bool {
		if h, _, err := net.SplitHostPort(n); err == nil {
			n = h
		}
		a, err := netip.ParseAddr(n)
		return err == nil && a == ip
	})
}
