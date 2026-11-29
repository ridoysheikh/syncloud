package api

import (
	"net/http"

	"github.com/ridoysheikh/syncloud/internal/dr"
)

// What is protected and what is at risk (Phase 29b).

type dataProtectionView struct {
	Items []dr.Item `json:"items"`
	// Carry is what to keep off the servers, with the secret access key and
	// the recovery key, to rebuild the cluster.
	Carry *carry `json:"carry,omitempty"`
}

func (s *Server) handleGetDataProtection(w http.ResponseWriter, r *http.Request) {
	if s.dr == nil {
		writeError(w, http.StatusNotFound, CodeNotFound, "disaster recovery is not available")
		return
	}
	if !s.requireBackups(w) {
		return
	}
	items := s.dr.Items(r.Context())
	if items == nil {
		items = []dr.Item{}
	}
	writeJSON(w, http.StatusOK, dataProtectionView{Items: items, Carry: s.backupSettings(r.Context()).Carry})
}
