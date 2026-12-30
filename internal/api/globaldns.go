package api

// The delegated subdomain (Phase 30e): load balancer servers answer for it,
// sending each visitor to the nearest region that is up.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/dns"
	"github.com/ridoysheikh/syncloud/internal/globaldns"
)

// geoCredit is shown with the location database, as its licence requires.
const geoCredit = "IP geolocation by DB-IP (https://db-ip.com)"

type nameServerView struct {
	Node         string `json:"node"`
	Host         string `json:"host,omitempty"`
	Address      string `json:"address"`
	Region       string `json:"region,omitempty"`
	Zone         string `json:"zone,omitempty"`
	LoadBalancer bool   `json:"loadBalancer"`
}

type globalName struct {
	Project string `json:"project"`
	Name    string `json:"name"`
}

type globalDNSView struct {
	Zone          string             `json:"zone"`
	ChallengeZone string             `json:"challengeZone,omitempty"`
	NameServers   []nameServerView   `json:"nameServers"`
	Candidates    []nameServerView   `json:"candidates"`
	Suggested     []string           `json:"suggested"`
	Records       []globaldns.Record `json:"records"`
	RecordErrors  []string           `json:"recordErrors"`
	Warnings      []string           `json:"warnings"`
	Projects      []globalName       `json:"projects"`
	// Provider: the parent domain has a DNS provider, which can create the records.
	Provider bool   `json:"provider"`
	Credit   string `json:"credit"`
}

func (s *Server) haveGlobalDNS(w http.ResponseWriter) bool {
	if s.globalDNS == nil {
		writeError(w, http.StatusServiceUnavailable, CodeInternal, "global DNS is not available")
		return false
	}
	return true
}

// recordZone is the registered domain with a provider that holds a name.
func (s *Server) recordZone(ctx context.Context, name string) (string, bool) {
	if s.dns == nil {
		return "", false
	}
	z, ok := s.dns.ZoneFor(ctx, name)
	if !ok || z.ProviderID == "" {
		return "", false
	}
	return z.Name, true
}

func (s *Server) globalDNSState(ctx context.Context) globalDNSView {
	c := s.globalDNS.Config()
	v := globalDNSView{Zone: c.Zone, NameServers: []nameServerView{}, Candidates: []nameServerView{}, Suggested: []string{},
		Records: s.globalDNS.Records(ctx), RecordErrors: []string{}, Warnings: s.globalDNS.Warnings(ctx), Projects: []globalName{}, Credit: geoCredit}
	nodes := s.globalDNS.Nodes(ctx)
	view := func(n globaldns.Node) nameServerView {
		return nameServerView{Node: n.Name, Address: n.IP.String(), Region: n.Region, Zone: n.Zone, LoadBalancer: n.LoadBalancer}
	}
	places := map[string]bool{}
	for _, n := range nodes {
		if !n.IP.Is4() {
			continue
		}
		v.Candidates = append(v.Candidates, view(n))
		// Two load balancers in different places.
		if place := n.Region + "/" + n.Zone; n.LoadBalancer && len(v.Suggested) < 2 && !places[place] {
			places[place] = true
			v.Suggested = append(v.Suggested, n.Name)
		}
	}
	if c.Zone == "" {
		return v
	}
	v.ChallengeZone = "acme." + c.Zone
	for i, name := range c.NameServers {
		ns := nameServerView{Node: name}
		if j := slices.IndexFunc(nodes, func(n globaldns.Node) bool { return n.Name == name }); j >= 0 {
			ns = view(nodes[j])
		}
		ns.Host = globaldns.Host(c.Zone, i)
		v.NameServers = append(v.NameServers, ns)
	}
	for _, p := range s.globalDNS.Pools(ctx) {
		if p.Name != "" {
			v.Projects = append(v.Projects, globalName{Project: p.Name, Name: p.Name + "." + c.Zone})
		}
	}
	_, v.Provider = s.recordZone(ctx, c.Zone)
	return v
}

func (s *Server) handleGetGlobalDNS(w http.ResponseWriter, r *http.Request) {
	if s.haveGlobalDNS(w) {
		writeJSON(w, http.StatusOK, s.globalDNSState(r.Context()))
	}
}

func (s *Server) handleSetGlobalDNS(w http.ResponseWriter, r *http.Request) {
	if !s.haveGlobalDNS(w) {
		return
	}
	var req struct {
		Zone          string   `json:"zone"`
		NameServers   []string `json:"nameServers"`
		CreateRecords bool     `json:"createRecords"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Zone) == "" {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "zone: the subdomain to hand over, such as lb.example.com")
		return
	}
	ctx := r.Context()
	if err := s.globalDNS.Configure(ctx, globaldns.Config{Zone: req.Zone, NameServers: req.NameServers}); err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	p, _ := principal(ctx)
	s.audit(r, p.User.ID, "globaldns:SetGlobalDNS", "srn:syncloud:global-dns", map[string]any{"zone": req.Zone, "nameServers": req.NameServers})
	failed := []string{}
	if req.CreateRecords {
		for _, rec := range s.globalDNS.Records(ctx) {
			zone, ok := s.recordZone(ctx, rec.Name)
			if !ok {
				failed = append(failed, rec.Name+": no DNS provider is connected for it: create it by hand")
				continue
			}
			_, err := s.dns.CreateRecord(ctx, zone, dns.Record{Type: rec.Type, Name: rec.Name, Content: rec.Value, TTL: 300})
			var exists *dns.ConflictError
			if errors.As(err, &exists) && exists.Record != nil && exists.Record.Type == rec.Type && strings.EqualFold(strings.TrimSuffix(exists.Record.Content, "."), rec.Value) {
				continue
			}
			if err != nil {
				failed = append(failed, rec.Type+" "+rec.Name+": "+err.Error())
			}
		}
	}
	v := s.globalDNSState(ctx)
	v.RecordErrors = failed
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleDeleteGlobalDNS(w http.ResponseWriter, r *http.Request) {
	if !s.haveGlobalDNS(w) {
		return
	}
	if err := s.globalDNS.Configure(r.Context(), globaldns.Config{}); err != nil {
		s.internalError(w, "turn off global DNS", err)
		return
	}
	p, _ := principal(r.Context())
	s.audit(r, p.User.ID, "globaldns:DeleteGlobalDNS", "srn:syncloud:global-dns", nil)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleCheckGlobalDNS(w http.ResponseWriter, r *http.Request) {
	if !s.haveGlobalDNS(w) {
		return
	}
	if s.dns == nil {
		writeError(w, http.StatusServiceUnavailable, CodeInternal, "lookups are not available")
		return
	}
	checks := s.globalDNS.Check(r.Context(), func(ctx context.Context, name, qtype string) (out []string) {
		answers, err := s.dns.Lookup(ctx, name, qtype, "public")
		if err != nil {
			return nil
		}
		for _, a := range answers {
			for _, v := range a.Values {
				if !slices.Contains(out, v) {
					out = append(out, v)
				}
			}
		}
		return out
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": checks})
}
