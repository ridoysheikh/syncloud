package traefik

import (
	"fmt"
	"strings"
)

// The Traefik of users' public TCP/UDP ports: entrypoints are static
// configuration, so opening a port restarts Traefik. Keeping those ports in
// their own container means that restart never cuts HTTP, the dashboard,
// the registry or the agents' connections.
const (
	PortsTaskID     = "sys-ports"
	EdgePortsTaskID = "sys-edge-ports"
)

// PortsCommand is that Traefik's command line.
func PortsCommand(entrypoints map[string]string, endpoint, tokenHeader, token string, s Settings) []string {
	level := s.LogLevel
	if level == "" {
		level = "INFO"
	}
	return append([]string{
		"--global.checkNewVersion=false",
		"--global.sendAnonymousUsage=false",
		"--log.level=" + level,
		"--providers.http.endpoint=" + endpoint,
		"--providers.http.pollInterval=2s",
		fmt.Sprintf("--providers.http.headers.%s=%s", tokenHeader, token),
	}, Entrypoints(entrypoints)...)
}

// IsPortEntrypoint reports an entrypoint of the port proxy ("tcp-20000",
// "udp-3478", "db-15432").
func IsPortEntrypoint(name string) bool {
	return strings.HasPrefix(name, "tcp-") || strings.HasPrefix(name, "udp-") || strings.HasPrefix(name, "db-")
}

// splitPorts keeps the part of a replica's configuration one of its two
// Traefiks serves: the TCP/UDP routers on port entrypoints (ports true),
// or everything else.
func splitPorts(cfg map[string]any, ports bool) map[string]any {
	for _, proto := range []string{"tcp", "udp"} {
		section, _ := cfg[proto].(map[string]any)
		if section == nil {
			continue
		}
		routers, _ := section["routers"].(map[string]any)
		drop := map[string]bool{}
		used := map[string]bool{}
		for name, v := range routers {
			r, _ := v.(map[string]any)
			eps, _ := r["entryPoints"].([]any)
			isPort := len(eps) > 0
			for _, e := range eps {
				ep, _ := e.(string)
				isPort = isPort && IsPortEntrypoint(ep)
			}
			if isPort != ports {
				drop[name] = true
				continue
			}
			if svc, ok := r["service"].(string); ok {
				used[svc] = true
			}
		}
		services, _ := section["services"].(map[string]any)
		for name := range drop {
			r, _ := routers[name].(map[string]any)
			if svc, ok := r["service"].(string); ok && !used[svc] {
				delete(services, svc)
			}
			delete(routers, name)
		}
		if len(routers) == 0 {
			delete(cfg, proto)
		}
	}
	if ports {
		delete(cfg, "http")
	}
	return cfg
}
