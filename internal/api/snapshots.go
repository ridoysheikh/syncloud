package api

import "net/http"

// Valkey snapshots in the recovery storage (Phase 29b).

func (s *Server) handleListDatabaseSnapshots(w http.ResponseWriter, r *http.Request) {
	d, ok := s.valkey(w, r)
	if !ok {
		return
	}
	items, err := s.databases.Snapshots(r.Context(), d)
	if err != nil {
		s.databaseErr(w, "list snapshots", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateDatabaseSnapshot(w http.ResponseWriter, r *http.Request) {
	d, ok := s.valkey(w, r)
	if !ok {
		return
	}
	snap, err := s.databases.TakeSnapshot(r.Context(), d)
	if err != nil {
		s.databaseErr(w, "take a snapshot", err)
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "database:CreateDatabaseSnapshot", dbSRN(d), map[string]any{"snapshot": snap.Name})
	writeJSON(w, http.StatusCreated, snap)
}
