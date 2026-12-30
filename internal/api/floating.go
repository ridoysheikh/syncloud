package api

// Floating IPs (Phase 30c): an address at a cloud provider, linked to a load
// balancer and moved to a healthy server of it.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/cloud"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// providerWait bounds a call to the provider's API made for a request.
const providerWait = 30 * time.Second

type floatingView struct {
	ID           string     `json:"id"`
	Provider     string     `json:"provider"`
	ProviderID   string     `json:"providerId"`
	ProviderType string     `json:"providerType"`
	IP           string     `json:"ip"`
	Project      string     `json:"project"` // "" is the default load balancer
	Configure    bool       `json:"configure"`
	Holder       string     `json:"holder"` // node name
	MovedAt      *time.Time `json:"movedAt,omitempty"`
	Error        string     `json:"error,omitempty"`
}

func (s *Server) floatingViews(ctx context.Context) ([]floatingView, error) {
	links, err := s.store.ListFloatingIPs(ctx)
	if err != nil {
		return nil, err
	}
	provs, err := s.store.ListCloudProviders(ctx)
	if err != nil {
		return nil, err
	}
	nodes := map[string]string{}
	if s.nodes != nil {
		for _, n := range s.nodes.List() {
			nodes[n.ID] = n.Name
		}
	}
	problems := map[string]string{}
	if s.floating != nil {
		for _, p := range s.floating.Problems() {
			problems[p.Name] = p.Error
		}
	}
	out := []floatingView{}
	for _, f := range links {
		v := floatingView{ID: f.ID, ProviderID: f.ProviderID, IP: f.IP, Project: f.Project, Configure: f.Configure,
			Holder: nodes[f.Holder], Error: problems[f.IP]}
		if i := slices.IndexFunc(provs, func(p store.CloudProvider) bool { return p.ID == f.ProviderID }); i >= 0 {
			v.Provider, v.ProviderType = provs[i].Name, provs[i].Type
		}
		if !f.MovedAt.IsZero() {
			v.MovedAt = &f.MovedAt
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) handleListFloatingIPs(w http.ResponseWriter, r *http.Request) {
	out, err := s.floatingViews(r.Context())
	if err != nil {
		s.internalError(w, "list floating IPs", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) findProvider(ctx context.Context, ref string) (store.CloudProvider, bool) {
	ps, _ := s.store.ListCloudProviders(ctx)
	for _, p := range ps {
		if p.ID == ref || p.Name == ref {
			return p, true
		}
	}
	return store.CloudProvider{}, false
}

// movable lists what a provider can move; it answers the request on failure.
func (s *Server) movable(w http.ResponseWriter, ctx context.Context, providerID string) ([]cloud.MovableAddress, bool) {
	ctx, cancel := context.WithTimeout(ctx, providerWait)
	defer cancel()
	p, err := s.pools.Addresses(ctx, providerID)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return nil, false
	}
	list, err := p.Addresses(ctx)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "the provider answered: "+err.Error())
		return nil, false
	}
	return list, true
}

func (s *Server) handleListProviderAddresses(w http.ResponseWriter, r *http.Request) {
	if !s.requirePools(w) {
		return
	}
	p, ok := s.findProvider(r.Context(), r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, CodeNotFound, "no such provider")
		return
	}
	list, ok := s.movable(w, r.Context(), p.ID)
	if !ok {
		return
	}
	links, err := s.store.ListFloatingIPs(r.Context())
	if err != nil {
		s.internalError(w, "list floating IPs", err)
		return
	}
	type item struct {
		ID     string `json:"id"`
		IP     string `json:"ip"`
		Name   string `json:"name"`
		Scope  string `json:"scope"`
		Linked bool   `json:"linked"`
	}
	out := []item{}
	for _, a := range list {
		out = append(out, item{ID: a.ID, IP: a.IP.String(), Name: a.Name, Scope: a.Scope,
			Linked: slices.ContainsFunc(links, func(f store.FloatingIP) bool { return f.ProviderID == p.ID && f.AddressID == a.ID })})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handleLinkFloatingIP(w http.ResponseWriter, r *http.Request) {
	if !s.requirePools(w) {
		return
	}
	var req struct {
		Provider string `json:"provider"`
		Address  string `json:"address"` // the provider's ID, or the IP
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
		writeError(w, http.StatusBadRequest, CodeBadRequest, "project "+req.Project+" has no load balancer of its own; link the address to the default one")
		return
	}
	list, ok := s.movable(w, r.Context(), p.ID)
	if !ok {
		return
	}
	i := slices.IndexFunc(list, func(a cloud.MovableAddress) bool { return a.ID == req.Address || a.IP.String() == req.Address })
	if i < 0 {
		writeError(w, http.StatusBadRequest, CodeBadRequest, p.Name+" has no address "+req.Address+" that can be moved")
		return
	}
	a := list[i]
	f := store.FloatingIP{ID: auth.NewID("fip_"), ProviderID: p.ID, AddressID: a.ID, IP: a.IP.String(), Project: req.Project,
		Configure: a.Configure, CreatedAt: s.now().Truncate(time.Second)}
	if err := s.store.PutFloatingIP(r.Context(), f); errors.Is(err, store.ErrNameTaken) {
		writeError(w, http.StatusConflict, CodeConflict, f.IP+" is linked already")
		return
	} else if err != nil {
		s.internalError(w, "link floating IP", err)
		return
	}
	s.floatingChanged()
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "nodepool:LinkFloatingIp", "srn:syncloud:floating-ip/"+f.ID, map[string]any{"ip": f.IP, "project": f.Project})
	writeJSON(w, http.StatusCreated, floatingView{ID: f.ID, Provider: p.Name, ProviderID: p.ID, ProviderType: p.Type, IP: f.IP, Project: f.Project, Configure: f.Configure})
}

func (s *Server) handleUnlinkFloatingIP(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	switch err := s.store.DeleteFloatingIP(r.Context(), id); {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, CodeNotFound, "no such floating IP")
		return
	case err != nil:
		s.internalError(w, "unlink floating IP", err)
		return
	}
	s.floatingChanged()
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "nodepool:UnlinkFloatingIp", "srn:syncloud:floating-ip/"+id, nil)
	w.WriteHeader(http.StatusNoContent)
}

// floatingChanged looks at the addresses again and tells their holders.
func (s *Server) floatingChanged() {
	if s.floating != nil {
		s.floating.Kick()
		if s.floating.Changed != nil {
			go s.floating.Changed()
		}
	}
}
