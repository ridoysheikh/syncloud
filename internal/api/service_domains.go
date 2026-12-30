package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/domain"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

type domainCheck struct {
	Host     string `json:"host"`
	Expected string `json:"expected"` // the first public IP an A record must point to
	// Targets are every IP the host must resolve to: the project's load
	// balancers, or the controller (D22); Missing are those it does not.
	Targets   []string `json:"targets"`
	Missing   []string `json:"missing"`
	Addresses []string `json:"addresses"` // what the host resolves to now
	Ready     bool     `json:"ready"`     // resolves to every target
	Partial   bool     `json:"partial"`   // to some of them only
	Record    string   `json:"record"`    // the DNS records to create, one per line
}

// checkDomain checks a custom domain of project ("" = the controller's).
func (s *Server) checkDomain(ctx context.Context, project, host string) domainCheck {
	c := domainCheck{Host: host, Targets: []string{}, Missing: []string{}, Addresses: []string{}}
	c.Targets = append(c.Targets, s.ingressAddresses(ctx, project)...)
	var records []string
	for _, ip := range c.Targets {
		records = append(records, host+". A "+ip)
	}
	// A wildcard is checked with a name nobody has made: a random label below it.
	probe := host
	if domain.IsWildcardHost(host) {
		probe = "syn-check-" + randLabel() + "." + strings.TrimPrefix(host, "*.")
	}
	c.Record = strings.Join(records, "\n")
	if len(c.Targets) > 0 {
		c.Expected = c.Targets[0]
	}
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, addrs := domain.Resolves(rctx, probe, c.Expected)
	if addrs != nil {
		c.Addresses = addrs
	}
	// A project's own load balancers must all be listed; the default one is
	// reached through any of its addresses. With a floating IP or a provider
	// load balancer, a name may well point at that alone.
	c.judge(s.ingress != nil && project != "" && len(s.ingress.Nodes(project)) > 0 && len(s.ingress.Extra(ctx, project)) == 0)
	return c
}

// ingressAddresses are where a project's traffic enters ("" = the default
// ingress): its load balancers', or the controller's and the edge pool's.
func (s *Server) ingressAddresses(ctx context.Context, project string) []string {
	if s.ingress != nil {
		if out := s.ingress.Expected(ctx, project); len(out) > 0 || project != "" && len(s.ingress.Nodes(project)) > 0 {
			return out
		}
	}
	if s.detector != nil {
		if ip, err := s.detector.PublicIP(ctx); err == nil {
			return []string{ip}
		}
	}
	return nil
}

// judge says whether the host's addresses lead to its targets: to every one
// (every), or only to targets, however many of them.
func (c *domainCheck) judge(every bool) {
	for _, ip := range c.Targets {
		if !slices.Contains(c.Addresses, ip) {
			c.Missing = append(c.Missing, ip)
		}
	}
	found := len(c.Targets) - len(c.Missing)
	c.Ready = len(c.Targets) > 0 && len(c.Missing) == 0
	if !every {
		c.Ready = found > 0 && !slices.ContainsFunc(c.Addresses, func(a string) bool { return !slices.Contains(c.Targets, a) })
	}
	c.Partial = !c.Ready && found > 0
}

func (s *Server) handleListServiceDomains(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	ds, err := s.store.ListDomains(r.Context(), sv.ID)
	if err != nil {
		s.internalError(w, "list domains", err)
		return
	}
	type item struct {
		store.Domain
		DNS         domainCheck `json:"dns"`
		Wildcard    bool        `json:"wildcard"`
		Certificate any         `json:"certificate"`
	}
	out := make([]item, 0, len(ds))
	for _, d := range ds {
		out = append(out, item{Domain: d, DNS: s.checkDomain(r.Context(), sv.Project, d.Host), Wildcard: domain.IsWildcardHost(d.Host), Certificate: s.certPlan(d.Host)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handleAddServiceDomain(w http.ResponseWriter, r *http.Request) {
	if !s.requireWorkloads(w) {
		return
	}
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	var req struct {
		Host        string `json:"host"`
		Port        string `json:"port"`
		Path        string `json:"path"`
		StripPrefix bool   `json:"stripPrefix"`
		RedirectTo  string `json:"redirectTo"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	host, wildcard, err := domain.NormalizeHost(req.Host)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	if msg := s.reservedHost(host, wildcard); msg != "" {
		writeError(w, http.StatusBadRequest, CodeBadRequest, msg)
		return
	}
	// A name under a registered domain needs a grant for the project (names
	// outside every registered domain are free, as before).
	if s.dns != nil {
		if err := s.dns.Allowed(r.Context(), sv.Project, host); err != nil {
			writeError(w, http.StatusForbidden, CodeForbidden, err.Error())
			return
		}
	}
	in := workload.DomainInput{Host: host, Port: req.Port, Path: req.Path, StripPrefix: req.StripPrefix}
	if req.RedirectTo != "" {
		if in.RedirectTo, err = domain.Normalize(req.RedirectTo); err != nil {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "redirectTo: "+err.Error())
			return
		}
	}
	d, err := s.workloads.AddDomain(r.Context(), sv.ID, in)
	if err != nil {
		s.workloadError(w, "add domain", err)
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "service:AddDomain", "srn:syncloud:service/"+sv.Project+"/"+sv.Environment+"/"+sv.Name, map[string]any{"host": host, "path": d.Path, "redirectTo": d.RedirectTo})
	writeJSON(w, http.StatusCreated, map[string]any{"domain": d, "dns": s.checkDomain(r.Context(), sv.Project, host), "certificate": s.certPlan(host)})
}

func (s *Server) handleRemoveServiceDomain(w http.ResponseWriter, r *http.Request) {
	if !s.requireWorkloads(w) {
		return
	}
	sv, ok := s.service(w, r)
	if !ok {
		return
	}
	host := r.PathValue("host")
	if err := s.workloads.RemoveDomain(r.Context(), sv.ID, host); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, CodeNotFound, "no such domain on this service")
		return
	} else if err != nil {
		s.internalError(w, "remove domain", err)
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "service:RemoveDomain", "srn:syncloud:service/"+sv.Project+"/"+sv.Environment+"/"+sv.Name, map[string]any{"host": host})
	w.WriteHeader(http.StatusNoContent)
}

// reservedHost says why a host cannot be a service's domain: the platform's
// own names, and wildcards that would cover them.
func (s *Server) reservedHost(host string, wildcard bool) string {
	if s.domains == nil {
		return ""
	}
	base := s.domains.Base()
	if base == "" {
		return ""
	}
	reserved := []string{base, domain.RegistryHost(base), domain.GitHost(base), "agent." + base, "db." + base}
	name := strings.TrimPrefix(host, "*.")
	for _, p := range reserved {
		if !wildcard && host == p {
			return host + " is used by the platform"
		}
		if wildcard && (name == p || strings.HasSuffix(p, "."+name)) {
			return host + " would cover " + p + ", which the platform uses"
		}
	}
	if !wildcard && strings.HasSuffix(host, ".db."+base) {
		return host + " is under db." + base + ", which the platform uses for databases"
	}
	return ""
}

// certPlan says how a host gets its certificate.
func (s *Server) certPlan(host string) any {
	if s.certs == nil {
		return nil
	}
	return s.certs.PlanFor(host)
}

func (s *Server) handleCheckDomain(w http.ResponseWriter, r *http.Request) {
	host, _, err := domain.NormalizeHost(r.URL.Query().Get("host"))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.checkDomain(r.Context(), r.URL.Query().Get("project"), host))
}

func randLabel() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
