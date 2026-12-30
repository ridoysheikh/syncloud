package api

// A provider's load balancers (Phase 30c): a person links one that exists,
// and its server targets are kept equal to the healthy load balancers.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/cloud"
	"github.com/ridoysheikh/syncloud/internal/store"
)

type balancerView struct {
	ID            string   `json:"id"`
	Provider      string   `json:"provider"`
	ProviderID    string   `json:"providerId"`
	BalancerID    string   `json:"balancerId"`
	Project       string   `json:"project"` // "" is the default load balancer
	Name          string   `json:"name"`
	IPs           []string `json:"ips"`
	ProxyProtocol bool     `json:"proxyProtocol"`
	Error         string   `json:"error,omitempty"`
}

// providerBalancers lists a provider's load balancers; it answers the request
// on failure.
func (s *Server) providerBalancers(w http.ResponseWriter, ctx context.Context, providerID string) ([]cloud.LoadBalancer, bool) {
	ctx, cancel := context.WithTimeout(ctx, providerWait)
	defer cancel()
	p, err := s.pools.BalancerProvider(ctx, providerID)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return nil, false
	}
	list, err := p.Balancers(ctx)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "the provider answered: "+err.Error())
		return nil, false
	}
	return list, true
}

func (s *Server) handleListProviderLoadBalancers(w http.ResponseWriter, r *http.Request) {
	if !s.requirePools(w) {
		return
	}
	p, ok := s.findProvider(r.Context(), r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, CodeNotFound, "no such provider")
		return
	}
	list, ok := s.providerBalancers(w, r.Context(), p.ID)
	if !ok {
		return
	}
	links, err := s.store.ListCloudBalancers(r.Context())
	if err != nil {
		s.internalError(w, "list load balancers", err)
		return
	}
	type item struct {
		ID            string   `json:"id"`
		Name          string   `json:"name"`
		IPs           []string `json:"ips"`
		ProxyProtocol bool     `json:"proxyProtocol"`
		Linked        bool     `json:"linked"`
	}
	out := []item{}
	for _, l := range list {
		i := item{ID: l.ID, Name: l.Name, IPs: []string{}, ProxyProtocol: l.ProxyProtocol,
			Linked: slices.ContainsFunc(links, func(b store.CloudBalancer) bool { return b.ProviderID == p.ID && b.BalancerID == l.ID })}
		for _, ip := range l.IPs {
			i.IPs = append(i.IPs, ip.String())
		}
		out = append(out, i)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handleListProviderBalancers(w http.ResponseWriter, r *http.Request) {
	links, err := s.store.ListCloudBalancers(r.Context())
	if err != nil {
		s.internalError(w, "list load balancers", err)
		return
	}
	provs, err := s.store.ListCloudProviders(r.Context())
	if err != nil {
		s.internalError(w, "list providers", err)
		return
	}
	problems := map[string]string{}
	if s.floating != nil {
		for _, p := range s.floating.Problems() {
			problems[p.Name] = p.Error
		}
	}
	out := []balancerView{}
	for _, b := range links {
		v := balancerView{ID: b.ID, ProviderID: b.ProviderID, BalancerID: b.BalancerID, Project: b.Project, Name: b.Name,
			IPs: strings.Fields(b.IPs), ProxyProtocol: b.ProxyProtocol, Error: problems[b.Name]}
		if i := slices.IndexFunc(provs, func(p store.CloudProvider) bool { return p.ID == b.ProviderID }); i >= 0 {
			v.Provider = provs[i].Name
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handleLinkProviderBalancer(w http.ResponseWriter, r *http.Request) {
	if !s.requirePools(w) {
		return
	}
	var req struct {
		Provider string `json:"provider"`
		Balancer string `json:"balancer"` // the provider's ID, or its name
		Project  string `json:"project"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	p, ok := s.findProvider(r.Context(), req.Provider)
	if !ok {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "no provider "+req.Provider)
		return
	}
	if req.Project != "" && (s.ingress == nil || len(s.ingress.Nodes(req.Project)) == 0) {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "project "+req.Project+" has no load balancer of its own; link it to the default one")
		return
	}
	list, ok := s.providerBalancers(w, r.Context(), p.ID)
	if !ok {
		return
	}
	i := slices.IndexFunc(list, func(l cloud.LoadBalancer) bool { return l.ID == req.Balancer || l.Name == req.Balancer })
	if i < 0 {
		writeError(w, http.StatusBadRequest, CodeBadRequest, p.Name+" has no load balancer "+req.Balancer)
		return
	}
	// Only what the person chose is stored here: the rest is filled in by the
	// syncer, which then notices what Traefik has to trust.
	b := store.CloudBalancer{ID: auth.NewID("plb_"), ProviderID: p.ID, BalancerID: list[i].ID, Project: req.Project,
		Name: list[i].Name, CreatedAt: s.now().Truncate(time.Second)}
	if err := s.store.PutCloudBalancer(r.Context(), b); errors.Is(err, store.ErrNameTaken) {
		writeError(w, http.StatusConflict, CodeConflict, b.Name+" is linked already")
		return
	} else if err != nil {
		s.internalError(w, "link load balancer", err)
		return
	}
	s.floatingChanged()
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "nodepool:LinkProviderBalancer", "srn:syncloud:provider-balancer/"+b.ID, map[string]any{"name": b.Name, "project": b.Project})
	writeJSON(w, http.StatusCreated, balancerView{ID: b.ID, Provider: p.Name, ProviderID: p.ID, BalancerID: b.BalancerID, Project: b.Project, Name: b.Name, IPs: []string{}})
}

func (s *Server) handleUnlinkProviderBalancer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	switch err := s.store.DeleteCloudBalancer(r.Context(), id); {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, CodeNotFound, "no such linked load balancer")
		return
	case err != nil:
		s.internalError(w, "unlink load balancer", err)
		return
	}
	// Its addresses lose their trust.
	if s.floating != nil && s.floating.TrustChanged != nil {
		s.floating.TrustChanged()
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "nodepool:UnlinkProviderBalancer", "srn:syncloud:provider-balancer/"+id, nil)
	w.WriteHeader(http.StatusNoContent)
}
