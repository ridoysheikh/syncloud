package api

// Where servers are (Phase 30b): the labels set by hand, and suggestions from
// the round trips the nodes measure between each other.

import (
	"cmp"
	"errors"
	"net/http"
	"slices"

	"github.com/ridoysheikh/syncloud/internal/mesh"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/topology"
)

// homeRegionFor is the home region a new project gets: the one with the most
// Ready servers, or none while no server has a region.
func homeRegionFor(list []nodes.View) string {
	ready := map[string]int{}
	for _, n := range list {
		if n.Status == store.NodeReady && n.Region != "" {
			ready[n.Region]++
		}
	}
	best := ""
	for region, count := range ready {
		if best == "" || count > ready[best] || count == ready[best] && region < best {
			best = region
		}
	}
	return best
}

func (s *Server) handleSetNodeLabels(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req topology.Place
	if !decodeJSON(w, r, &req) {
		return
	}
	if !topology.ValidLabel(req.Region) || !topology.ValidLabel(req.Zone) {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "a region or zone is letters, digits, dots, dashes and underscores, at most 63")
		return
	}
	if err := s.store.SetNodePlace(r.Context(), id, req.Region, req.Zone); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, CodeNotFound, "no such node")
		return
	} else if err != nil {
		s.internalError(w, "set node labels", err)
		return
	}
	s.nodes.SetPlace(r.Context(), id, req)
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "node:SetLabels", "srn:syncloud:node/"+id, map[string]any{"region": req.Region, "zone": req.Zone})
	if s.workloads != nil {
		s.workloads.EnqueueAll()
	}
	v, _ := s.nodes.Get(id)
	writeJSON(w, http.StatusOK, v)
}

type placeSuggestion struct {
	NodeID string `json:"nodeId"`
	Name   string `json:"name"`
	Region string `json:"region"`
	Zone   string `json:"zone"`
}

// placeSuggestions proposes labels for the nodes that lack a region or zone.
func placeSuggestions(views []mesh.NodeView, list []nodes.View) []placeSuggestion {
	rtt := mesh.Distances(views)
	known := map[string]topology.Place{}
	for _, n := range list {
		known[n.ID] = topology.Place{Region: n.Region, Zone: n.Zone}
	}
	suggested := topology.Suggest(rtt, known)
	out := []placeSuggestion{}
	for _, n := range list {
		p, ok := suggested[n.ID]
		if !ok || (n.Region != "" && n.Zone != "") {
			continue
		}
		out = append(out, placeSuggestion{NodeID: n.ID, Name: n.Name, Region: p.Region, Zone: p.Zone})
	}
	slices.SortFunc(out, func(a, b placeSuggestion) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

func (s *Server) handlePlaceSuggestions(w http.ResponseWriter, r *http.Request) {
	out := []placeSuggestion{}
	if s.mesh != nil {
		views, err := s.mesh.List(r.Context())
		if err != nil {
			s.internalError(w, "mesh state", err)
			return
		}
		out = placeSuggestions(views, s.nodes.List())
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}
