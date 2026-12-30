package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/ridoysheikh/syncloud/internal/heartbeat"
)

// Heartbeat calls an address while the platform is healthy.
type Heartbeat interface {
	Status(context.Context) heartbeat.Status
	Set(context.Context, string) error
	Test(context.Context) error
}

const heartbeatResource = "srn:syncloud:settings/heartbeat"

func (s *Server) requireHeartbeat(w http.ResponseWriter) bool {
	if s.heartbeat == nil {
		writeError(w, http.StatusNotFound, CodeNotFound, "the heartbeat is not available")
		return false
	}
	return true
}

func (s *Server) handleGetHeartbeat(w http.ResponseWriter, r *http.Request) {
	if !s.requireHeartbeat(w) {
		return
	}
	writeJSON(w, http.StatusOK, s.heartbeat.Status(r.Context()))
}

func (s *Server) handleSetHeartbeat(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL string `json:"url"`
	}
	if !s.requireHeartbeat(w) || !decodeJSON(w, r, &in) {
		return
	}
	if in.URL == "" {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "url is required (DELETE turns the heartbeat off)")
		return
	}
	s.putHeartbeat(w, r, in.URL, "settings:SetHeartbeat", func() {
		writeJSON(w, http.StatusOK, s.heartbeat.Status(r.Context()))
	})
}

func (s *Server) handleDeleteHeartbeat(w http.ResponseWriter, r *http.Request) {
	if !s.requireHeartbeat(w) {
		return
	}
	s.putHeartbeat(w, r, "", "settings:DeleteHeartbeat", func() { w.WriteHeader(http.StatusNoContent) })
}

func (s *Server) putHeartbeat(w http.ResponseWriter, r *http.Request, url, action string, done func()) {
	switch err := s.heartbeat.Set(r.Context(), url); {
	case errors.Is(err, heartbeat.ErrURL):
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	case err != nil:
		s.internalError(w, "set the heartbeat", err)
		return
	}
	u, _ := currentUser(r.Context())
	// The host only: the address is a secret.
	s.audit(r, u.ID, action, heartbeatResource, map[string]any{"host": s.heartbeat.Status(r.Context()).Host})
	done()
}

// handleTestHeartbeat makes one call; a failed one is reported, not an error.
func (s *Server) handleTestHeartbeat(w http.ResponseWriter, r *http.Request) {
	if !s.requireHeartbeat(w) {
		return
	}
	if err := s.heartbeat.Test(r.Context()); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"sent": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true})
}
