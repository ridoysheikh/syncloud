package api

import (
	"context"
	"net/http"
	"time"

	"github.com/ridoysheikh/syncloud/internal/recovery"
)

// A cluster being recovered on a new server (Phase 29c).

// Recovery shows a recovery's progress and tries failed items again.
type Recovery interface {
	View() recovery.State
	Retry(ctx context.Context, id string, target *time.Time) error
}

type recoveryView struct {
	// Recovery is null when this cluster was never recovered.
	Recovery *recovery.State `json:"recovery"`
	// Standby is why this controller writes nothing outside ("" when it does).
	Standby string `json:"standby,omitempty"`
}

func (s *Server) recoveryView() recoveryView {
	var v recoveryView
	if s.recovery != nil {
		if st := s.recovery.View(); st.ID != "" {
			if st.Move != nil {
				shown := *st.Move
				shown.Token, shown.Receiver = "", ""
				st.Move = &shown
			}
			v.Recovery = &st
		}
	}
	if s.backups != nil {
		v.Standby, _ = s.backups.Standby()
	}
	return v
}

func (s *Server) handleGetRecovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.recoveryView())
}

func (s *Server) handleRetryRecoveryItem(w http.ResponseWriter, r *http.Request) {
	if s.recovery == nil {
		writeError(w, http.StatusNotFound, CodeNotFound, "recovery is not available")
		return
	}
	var req struct {
		TargetTime *time.Time `json:"targetTime"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	if err := s.recovery.Retry(r.Context(), id, req.TargetTime); err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	p, _ := principal(r.Context())
	s.audit(r, p.User.ID, "backup:RetryRecoveryItem", "srn:syncloud:recovery/"+id, map[string]any{"targetTime": req.TargetTime})
	writeJSON(w, http.StatusOK, s.recoveryView())
}
