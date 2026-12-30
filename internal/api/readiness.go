package api

import (
	"net/http"

	"github.com/ridoysheikh/syncloud/internal/readiness"
)

const readinessResource = "srn:syncloud:readiness"

// weakPoints lists the findings the caller may know about: each names what
// somebody needs to be able to read to be shown it.
func (s *Server) weakPoints(r *http.Request) []readiness.Finding {
	out := []readiness.Finding{}
	if s.readiness != nil {
		for _, f := range s.readiness(r.Context()) {
			if s.can(r, f.Action, f.Resource) {
				out = append(out, f)
			}
		}
	}
	return out
}

func (s *Server) handleGetReadiness(w http.ResponseWriter, r *http.Request) {
	out := s.weakPoints(r)
	if s.risks != nil {
		marked, err := s.risks.Mark(r.Context(), out)
		if err != nil {
			s.internalError(w, "read the accepted risks", err)
			return
		}
		out = marked
	}
	writeJSON(w, http.StatusOK, map[string]any{"findings": out})
}

// handleAcceptRisk leaves one finding as it is: no alert until it gets worse.
func (s *Server) handleAcceptRisk(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key string `json:"key"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	for _, f := range s.weakPoints(r) {
		if f.Key != in.Key || s.risks == nil {
			continue
		}
		if !s.allowedRisk(w, r, "readiness:AcceptRisk", f.Resource) {
			return
		}
		u, _ := currentUser(r.Context())
		if err := s.risks.Accept(r.Context(), f, u.ID); err != nil {
			s.internalError(w, "accept the risk", err)
			return
		}
		s.audit(r, u.ID, "readiness:AcceptRisk", readinessResource, map[string]any{"finding": f.Key})
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeError(w, http.StatusNotFound, CodeNotFound, "there is no such finding")
}

func (s *Server) handleUnacceptRisk(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	var x readiness.Acceptance
	var found bool
	if s.risks != nil {
		var err error
		if x, found, err = s.risks.Get(r.Context(), key); err != nil {
			s.internalError(w, "read the accepted risks", err)
			return
		}
	}
	// The finding may be gone: its acceptance says who it concerns.
	if !found || !s.can(r, x.Action, x.Resource) {
		writeError(w, http.StatusNotFound, CodeNotFound, "that finding is not accepted")
		return
	}
	if !s.allowedRisk(w, r, "readiness:UnacceptRisk", x.Resource) {
		return
	}
	if err := s.risks.Undo(r.Context(), key); err != nil {
		s.internalError(w, "stop accepting the risk", err)
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "readiness:UnacceptRisk", readinessResource, map[string]any{"finding": key})
	w.WriteHeader(http.StatusNoContent)
}

// allowedRisk checks action on what the finding is about, and answers if not.
func (s *Server) allowedRisk(w http.ResponseWriter, r *http.Request, action, resource string) bool {
	d := s.decide(r, action, resource)
	if !d.Allowed {
		s.denied(w, r, action, resource, d.Reason)
	}
	return d.Allowed
}
