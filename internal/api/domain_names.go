package api

import (
	"net/http"
	"sort"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/dns"
	"github.com/ridoysheikh/syncloud/internal/domain"
)

// domainName is a hostname under a domain that something in the cluster
// answers, and the addresses its DNS record must point to.
type domainName struct {
	Host        string `json:"host"`
	Kind        string `json:"kind"` // platform | custom | generated | database
	Project     string `json:"project,omitempty"`
	Environment string `json:"environment,omitempty"`
	// Name is the service or database; for platform names, what it serves.
	Name       string   `json:"name,omitempty"`
	Path       string   `json:"path,omitempty"`
	RedirectTo string   `json:"redirectTo,omitempty"`
	Targets    []string `json:"targets"`
}

// handleListDomainNames lists every name in use under a domain, across all
// projects the caller may see.
func (s *Server) handleListDomainNames(w http.ResponseWriter, r *http.Request) {
	if !s.requireDNS(w) {
		return
	}
	ctx := r.Context()
	z, err := s.dns.Zone(ctx, r.PathValue("zone"))
	if err != nil {
		s.dnsError(w, "list domain names", err)
		return
	}
	shared := []string{}
	if s.detector != nil {
		if ip, err := s.detector.PublicIP(ctx); err == nil {
			shared = []string{ip}
		}
	}
	targets := func(project string) []string {
		if s.ingress != nil && project != "" && len(s.ingress.Nodes(project)) > 0 {
			return nonNil(s.ingress.Expected(ctx, project))
		}
		return shared
	}
	items := []domainName{}
	seen := map[string]bool{}
	add := func(n domainName) {
		key := n.Host + n.Path
		if n.Host == "" || seen[key] || !dns.InZone(strings.TrimPrefix(n.Host, "*."), z.Name) {
			return
		}
		seen[key] = true
		if n.Targets == nil {
			n.Targets = targets(n.Project)
		}
		items = append(items, n)
	}
	base := ""
	if s.domains != nil {
		base = s.domains.Base()
	}
	if base != "" {
		add(domainName{Host: base, Kind: "platform", Name: "dashboard and API"})
		add(domainName{Host: domain.RegistryHost(base), Kind: "platform", Name: "image registry"})
	}
	if s.workloads != nil {
		svcs, err := s.store.ListServices(ctx)
		if err != nil {
			s.internalError(w, "list services", err)
			return
		}
		type owner struct{ project, env, name string }
		byID := map[string]owner{}
		for _, sv := range svcs {
			byID[sv.ID] = owner{sv.Project, sv.Environment, sv.Name}
		}
		for _, rt := range s.workloads.Routes(ctx, base) {
			o, ok := byID[rt.ServiceID]
			if !ok || !s.can(r, "service:GetService", serviceSRN(o.project, o.env, o.name)) {
				continue
			}
			kind := "custom"
			if rt.Generated {
				kind = "generated"
			}
			add(domainName{Host: rt.Host, Kind: kind, Project: o.project, Environment: o.env, Name: o.name,
				Path: rt.Path, RedirectTo: rt.RedirectTo})
		}
	}
	if s.databases != nil {
		all, err := s.databases.List(ctx)
		if err != nil {
			s.internalError(w, "list databases", err)
			return
		}
		for _, d := range all {
			if !d.Public.Enabled || !s.can(r, "database:GetDatabase", databaseSRN(d.Project, d.Environment, d.Name)) {
				continue
			}
			for _, host := range []string{d.Public.Host, d.Public.ReadHost} {
				add(domainName{Host: host, Kind: "database", Project: d.Project, Environment: d.Environment, Name: d.Name, Targets: shared})
			}
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Host != items[j].Host {
			return items[i].Host < items[j].Host
		}
		return items[i].Path < items[j].Path
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "shared": shared})
}
