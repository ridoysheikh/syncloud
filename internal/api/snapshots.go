package api

import "net/http"

// Valkey snapshots, in the recovery storage or the database's own bucket.

func (s *Server) handleListDatabaseSnapshots(w http.ResponseWriter, r *http.Request) {
	d, ok := s.valkey(w, r)
	if !ok {
		return
	}
	status, err := s.databases.SnapshotStatus(r.Context(), d)
	if err != nil {
		s.databaseErr(w, "list snapshots", err)
		return
	}
	writeJSON(w, http.StatusOK, status)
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
