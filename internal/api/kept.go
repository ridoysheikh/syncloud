package api

import "net/http"

// The backups of deleted databases (Phase 29b).

func (s *Server) handleListKeptBackups(w http.ResponseWriter, r *http.Request) {
	if s.databases == nil {
		writeError(w, http.StatusNotFound, CodeNotFound, "databases are not available")
		return
	}
	items, err := s.databases.KeptArchives(r.Context())
	if err != nil {
		s.databaseErr(w, "list kept backups", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handlePurgeKeptBackup(w http.ResponseWriter, r *http.Request) {
	if s.databases == nil {
		writeError(w, http.StatusNotFound, CodeNotFound, "databases are not available")
		return
	}
	id := r.PathValue("id")
	if err := s.databases.PurgeKept(r.Context(), id); err != nil {
		s.databaseErr(w, "purge kept backup", err)
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "backup:PurgeKeptBackup", "srn:syncloud:backup/kept/"+id, nil)
	w.WriteHeader(http.StatusNoContent)
}
