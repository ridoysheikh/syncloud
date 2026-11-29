package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

type backupSettings struct {
	Configured bool           `json:"configured"`
	Config     *backup.Config `json:"config"`
	Status     backup.Status  `json:"status"`
	// RecoveryKeySetAt is when the recovery key was made or last rotated
	// (on the host: syncloud-controller recovery-key rotate). The key
	// itself is never served.
	RecoveryKeySetAt *time.Time `json:"recoveryKeySetAt"`
	// InsideCluster: the storage is on this cluster, so it is lost with it.
	InsideCluster bool `json:"insideCluster"`
	// Standby is why this controller writes nothing outside ("" when it does).
	Standby string `json:"standby,omitempty"`
	// Carry is what a person keeps off the servers, with the recovery key
	// and the secret access key, to rebuild the cluster.
	Carry *carry `json:"carry,omitempty"`
}

type carry struct {
	URL         string `json:"url"`
	Region      string `json:"region,omitempty"`
	Bucket      string `json:"bucket"`
	Prefix      string `json:"prefix,omitempty"`
	AccessKeyID string `json:"accessKeyId"`
}

func (s *Server) backupSettings(ctx context.Context) backupSettings {
	out := backupSettings{Status: s.backups.Status()}
	if s.secrets != nil {
		if at := s.secrets.RecoveryKeySetAt(); !at.IsZero() {
			out.RecoveryKeySetAt = &at
		}
	}
	if c, ok := s.backups.Config(); ok {
		out.Configured, out.Config = true, &c
		out.InsideCluster = backup.InsideCluster(c.Endpoint, s.nodeAddresses(ctx))
		out.Standby, _ = s.backups.Standby()
		out.Carry = &carry{URL: c.Endpoint, Region: c.Region, Bucket: c.Bucket, Prefix: c.Prefix, AccessKeyID: c.AccessKeyID}
	}
	return out
}

// nodeAddresses are the nodes' public addresses (their mesh endpoints).
func (s *Server) nodeAddresses(ctx context.Context) []string {
	if s.store == nil {
		return nil
	}
	nets, err := s.store.ListNodeNetworks(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, n := range nets {
		if n.Endpoint != "" {
			out = append(out, n.Endpoint)
		}
	}
	return out
}

func (s *Server) requireBackups(w http.ResponseWriter) bool {
	if s.backups == nil {
		writeError(w, http.StatusNotFound, CodeNotFound, "backups are not available")
		return false
	}
	return true
}

func (s *Server) handleGetBackupConfig(w http.ResponseWriter, r *http.Request) {
	if s.requireBackups(w) {
		writeJSON(w, http.StatusOK, s.backupSettings(r.Context()))
	}
}

func (s *Server) handleSetBackupConfig(w http.ResponseWriter, r *http.Request) {
	if !s.requireBackups(w) {
		return
	}
	var c backup.Config
	if !decodeJSON(w, r, &c) {
		return
	}
	if err := s.backups.SetConfig(r.Context(), c); err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "backups:SetConfig", "srn:syncloud:settings/backups", map[string]any{"endpoint": c.Endpoint, "bucket": c.Bucket})
	writeJSON(w, http.StatusOK, s.backupSettings(r.Context()))
}

func (s *Server) handleDeleteBackupConfig(w http.ResponseWriter, r *http.Request) {
	if !s.requireBackups(w) {
		return
	}
	if err := s.backups.Disable(r.Context()); err != nil {
		s.internalError(w, "disable backups", err)
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "backups:Disable", "srn:syncloud:settings/backups", nil)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	if !s.requireBackups(w) {
		return
	}
	items, err := s.backups.List(r.Context())
	if errors.Is(err, backup.ErrNotConfigured) {
		writeError(w, http.StatusConflict, CodeConflict, err.Error())
		return
	} else if err != nil {
		writeError(w, http.StatusBadGateway, CodeInternal, "list backups: "+err.Error())
		return
	}
	if items == nil {
		items = []backup.Object{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleRunBackup(w http.ResponseWriter, r *http.Request) {
	if !s.requireBackups(w) {
		return
	}
	obj, err := s.backups.RunNow(r.Context())
	if errors.Is(err, backup.ErrNotConfigured) {
		writeError(w, http.StatusConflict, CodeConflict, err.Error())
		return
	} else if err != nil {
		writeError(w, http.StatusBadGateway, CodeInternal, "backup failed: "+err.Error())
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "backups:Run", "srn:syncloud:backup/"+obj.Name, nil)
	writeJSON(w, http.StatusCreated, obj)
}

// handleDownloadBackup streams a fresh encrypted bundle. It is useless
// without the recovery key, but still audited.
func (s *Server) handleDownloadBackup(w http.ResponseWriter, r *http.Request) {
	if !s.requireBackups(w) {
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "backups:Download", "srn:syncloud:backup/download", nil)
	name := "syncloud-" + s.now().UTC().Format("20060102T150405Z") + backup.Ext
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	if err := s.backups.WriteBundle(r.Context(), w); err != nil {
		s.log.Error("download backup", "err", err, "after", time.Since(s.now()))
	}
}
