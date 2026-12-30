package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/metrics"
	"github.com/ridoysheikh/syncloud/internal/secgroup"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// ── managed databases (Phase 12) ────────────────────────────────────────────

func (s *Server) requireDatabases(w http.ResponseWriter) bool {
	if s.databases == nil {
		writeError(w, http.StatusNotFound, CodeNotFound, "managed databases are not enabled")
		return false
	}
	return true
}

// database resolves {database} (names are unique in the cluster).
func (s *Server) database(w http.ResponseWriter, r *http.Request) (store.Database, bool) {
	if !s.requireDatabases(w) {
		return store.Database{}, false
	}
	d, err := s.store.DatabaseByName(r.Context(), r.PathValue("database"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, CodeNotFound, "no database "+r.PathValue("database"))
		return d, false
	} else if err != nil {
		s.internalError(w, "get database", err)
		return d, false
	}
	return d, true
}

// valkey resolves a database whose engine has the Valkey tools (explorer,
// console, failover).
func (s *Server) valkey(w http.ResponseWriter, r *http.Request) (store.Database, bool) {
	d, ok := s.database(w, r)
	if ok && d.Engine != dbs.EngineValkey {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "this tool is for Valkey databases; "+d.Name+" runs "+d.Engine)
		return d, false
	}
	return d, ok
}

func (s *Server) databaseErr(w http.ResponseWriter, what string, err error) {
	var inv dbs.ErrInvalid
	switch {
	case errors.As(err, &inv):
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
	case errors.Is(err, dbs.ErrNoKey), errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, CodeNotFound, err.Error())
	case errors.Is(err, dbs.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, CodeInternal, err.Error())
	default:
		s.internalError(w, what, err)
	}
}

// dbSRN names a database for IAM: under its environment, or at the top
// level when standalone.
func dbSRN(d store.Database) string { return databaseSRN(d.Project, d.Environment, d.Name) }

func databaseSRN(project, env, name string) string {
	if project == "" {
		return "srn:syncloud:database/" + name
	}
	return envSRN(project, env) + "/database/" + name
}

// dbPeerExists checks access-list references.
func (s *Server) dbPeerExists(r *http.Request) func(p secgroup.Peer) bool {
	return func(p secgroup.Peer) bool { return s.peerExists(r.Context(), p) }
}

func (s *Server) handleListDatabaseEngines(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": dbs.Engines})
}

func (s *Server) handleListAllDatabases(w http.ResponseWriter, r *http.Request) {
	if !s.requireDatabases(w) {
		return
	}
	items, err := s.databases.List(r.Context())
	if err != nil {
		s.internalError(w, "list databases", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": s.filterItems(r, items, itemDatabase)})
}

func (s *Server) handleListDatabases(w http.ResponseWriter, r *http.Request) {
	if !s.requireDatabases(w) {
		return
	}
	e, ok := s.environment(w, r)
	if !ok {
		return
	}
	all, err := s.databases.List(r.Context())
	if err != nil {
		s.internalError(w, "list databases", err)
		return
	}
	items := []dbs.View{}
	for _, v := range all {
		if v.Project == r.PathValue("project") && v.Environment == e.Name {
			items = append(items, v)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// mayReadKept reports whether the caller may restore a deleted database's
// backup: it holds the database's data, so it takes the right to read that
// database's credentials, as restoring a living one does. It answers the
// request when not.
func (s *Server) mayReadKept(w http.ResponseWriter, r *http.Request, id string) bool {
	k, err := s.store.KeptArchive(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, CodeNotFound, "no kept backup "+id)
		return false
	} else if err != nil {
		s.internalError(w, "kept backup", err)
		return false
	}
	res := databaseSRN(k.Project, k.Environment, k.Name)
	if d := s.decide(r, "database:GetDatabaseCredentials", res); !d.Allowed {
		s.denied(w, r, "database:GetDatabaseCredentials", res, d.Reason)
		return false
	}
	return true
}

// handleCreateDatabase creates a standalone database, or one in the project
// environment the body names. The action is checked on that exact resource.
func (s *Server) handleCreateDatabase(w http.ResponseWriter, r *http.Request) {
	if !s.requireDatabases(w) {
		return
	}
	var req struct {
		Name        string      `json:"name"`
		Engine      string      `json:"engine"`
		Version     string      `json:"version"`
		Project     string      `json:"project"`
		Environment string      `json:"environment"`
		Spec        dbs.Spec    `json:"spec"`
		Network     dbs.Network `json:"network"`
		// Restore creates a PostgreSQL cluster from another one's backups.
		Restore *dbs.PgRestore `json:"restore"`
		// Snapshot creates a Valkey database from a snapshot.
		Snapshot *dbs.SnapshotRestore `json:"snapshot"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	cr := dbs.CreateRequest{Name: req.Name, Engine: req.Engine, Version: req.Version, Spec: req.Spec, Network: req.Network, Exists: s.dbPeerExists(r), Restore: req.Restore, Snapshot: req.Snapshot}
	if sn := req.Snapshot; sn != nil {
		// A snapshot holds the source's data.
		if sn.Kept != "" {
			if !s.mayReadKept(w, r, sn.Kept) {
				return
			}
		} else if src, err := s.store.DatabaseByName(r.Context(), sn.From); err == nil {
			if d := s.decide(r, "database:GetDatabaseCredentials", dbSRN(src)); !d.Allowed {
				s.denied(w, r, "database:GetDatabaseCredentials", dbSRN(src), d.Reason)
				return
			}
		}
	}
	if req.Restore != nil && req.Restore.Kept != "" {
		if !s.mayReadKept(w, r, req.Restore.Kept) {
			return
		}
	} else if req.Restore != nil && req.Restore.Archive == nil {
		// A restore copies the source's data and passwords: it takes the
		// right to read the source's credentials.
		src, err := s.store.DatabaseByName(r.Context(), req.Restore.From)
		if err != nil {
			writeError(w, http.StatusNotFound, CodeNotFound, "no database "+req.Restore.From)
			return
		}
		if d := s.decide(r, "database:GetDatabaseCredentials", dbSRN(src)); !d.Allowed {
			s.denied(w, r, "database:GetDatabaseCredentials", dbSRN(src), d.Reason)
			return
		}
	}
	if req.Project != "" || req.Environment != "" {
		if req.Project == "" || req.Environment == "" {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "give both project and environment, or neither for a standalone database")
			return
		}
		p, err := s.store.ProjectByName(r.Context(), req.Project)
		if err != nil {
			writeError(w, http.StatusNotFound, CodeNotFound, "no project "+req.Project)
			return
		}
		e, err := s.store.EnvironmentByName(r.Context(), p.ID, req.Environment)
		if err != nil {
			writeError(w, http.StatusNotFound, CodeNotFound, "no environment "+req.Environment+" in "+req.Project)
			return
		}
		cr.Env = &e
	}
	res := databaseSRN(req.Project, req.Environment, req.Name)
	if d := s.decide(r, "database:CreateDatabase", res); !d.Allowed {
		s.denied(w, r, "database:CreateDatabase", res, d.Reason)
		return
	}
	u, _ := currentUser(r.Context())
	cr.Actor = u.Email
	v, err := s.databases.Create(r.Context(), cr)
	if err != nil {
		s.databaseErr(w, "create database", err)
		return
	}
	restore := req.Restore
	if restore != nil && restore.Archive != nil {
		cp, a := *restore, *restore.Archive
		a.Key = map[bool]string{true: "(set)"}[a.Key != ""] // never in the audit log
		cp.Archive = &a
		restore = &cp
	}
	s.audit(r, u.ID, "database:Create", res, map[string]any{"engine": v.Engine, "memory": v.Spec.Memory, "replicas": v.Spec.Replicas, "public": v.Network.Public.Enabled, "restore": restore})
	writeJSON(w, http.StatusCreated, v)
}

// handleInspectPgArchive reads a WAL-G archive written outside SynCloud:
// its base backups, restore window, version and encryption.
func (s *Server) handleInspectPgArchive(w http.ResponseWriter, r *http.Request) {
	if !s.requireDatabases(w) {
		return
	}
	var req dbs.PgArchive
	if !decodeJSON(w, r, &req) {
		return
	}
	out, err := s.databases.InspectArchive(r.Context(), req)
	if err != nil {
		s.databaseErr(w, "inspect archive", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleSetDatabaseNetwork(w http.ResponseWriter, r *http.Request) {
	d, ok := s.database(w, r)
	if !ok {
		return
	}
	var req dbs.Network
	if !decodeJSON(w, r, &req) {
		return
	}
	u, _ := currentUser(r.Context())
	v, err := s.databases.SetNetwork(r.Context(), d.ID, req, s.dbPeerExists(r), u.Email)
	if err != nil {
		s.databaseErr(w, "set database network", err)
		return
	}
	s.audit(r, u.ID, "database:SetNetwork", dbSRN(d), map[string]any{"access": v.Network.Access, "public": v.Network.Public.Enabled, "allow": v.Network.Public.Allow})
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleGetDatabase(w http.ResponseWriter, r *http.Request) {
	d, ok := s.database(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.databases.View(r.Context(), d))
}

func (s *Server) handleUpdateDatabase(w http.ResponseWriter, r *http.Request) {
	d, ok := s.database(w, r)
	if !ok {
		return
	}
	var req struct {
		Spec dbs.Spec `json:"spec"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	u, _ := currentUser(r.Context())
	v, err := s.databases.Update(r.Context(), d.ID, req.Spec, u.Email)
	if err != nil {
		s.databaseErr(w, "update database", err)
		return
	}
	s.audit(r, u.ID, "database:Update", dbSRN(d), map[string]any{"memory": v.Spec.Memory, "replicas": v.Spec.Replicas})
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleDeleteDatabase(w http.ResponseWriter, r *http.Request) {
	d, ok := s.database(w, r)
	if !ok {
		return
	}
	if err := s.databases.Delete(r.Context(), d.ID); err != nil {
		s.databaseErr(w, "delete database", err)
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "database:Delete", dbSRN(d), nil)
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) handleDatabaseCredentials(w http.ResponseWriter, r *http.Request) {
	d, ok := s.database(w, r)
	if !ok {
		return
	}
	c, err := s.databases.Credentials(r.Context(), d)
	if err != nil {
		s.internalError(w, "database credentials", err)
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "database:GetCredentials", dbSRN(d), nil)
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) handleFailoverDatabase(w http.ResponseWriter, r *http.Request) {
	d, ok := s.database(w, r)
	if !ok {
		return
	}
	if err := s.databases.Failover(r.Context(), d.ID); err != nil {
		s.databaseErr(w, "failover", err)
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "database:Failover", dbSRN(d), nil)
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) handleReplaceDatabaseMember(w http.ResponseWriter, r *http.Request) {
	d, ok := s.database(w, r)
	if !ok {
		return
	}
	u, _ := currentUser(r.Context())
	member := r.PathValue("member")
	if err := s.databases.ReplaceMember(r.Context(), d.ID, member, u.Email); err != nil {
		s.databaseErr(w, "replace database member", err)
		return
	}
	s.audit(r, u.ID, "database:ReplaceDatabaseMember", dbSRN(d), map[string]any{"member": member})
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) handleDatabaseMetrics(w http.ResponseWriter, r *http.Request) {
	d, ok := s.database(w, r)
	if !ok {
		return
	}
	if s.metrics == nil {
		writeError(w, http.StatusNotFound, CodeNotFound, "metrics are not enabled")
		return
	}
	rng, ok := metricsRange(w, r)
	if !ok {
		return
	}
	res, err := s.metrics.Database(r.Context(), d.ID, metrics.Ranges[rng], s.now())
	if err != nil {
		s.metricsErr(w, err)
		return
	}
	names := map[string]string{}
	for _, x := range s.databases.View(r.Context(), d).Members {
		names[x.ID] = x.Name
	}
	for _, chart := range []string{"containerCpu", "containerMemory"} {
		for i, series := range res.Charts[chart] {
			if n := names[series.Key]; n != "" {
				res.Charts[chart][i].Key = n
			}
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDatabaseEvents(w http.ResponseWriter, r *http.Request) {
	d, ok := s.database(w, r)
	if !ok {
		return
	}
	limit, before, ok := pageParams(w, r, 100, 500)
	if !ok {
		return
	}
	ev, err := s.databases.Events(r.Context(), d.ID, limit, before)
	if err != nil {
		s.internalError(w, "database events", err)
		return
	}
	writePage(w, ev, limit, func(e store.DatabaseEvent) string { return strconv.FormatInt(e.ID, 10) })
}

// ── explorer ────────────────────────────────────────────────────────────────

func (s *Server) handleScanDatabaseKeys(w http.ResponseWriter, r *http.Request) {
	d, ok := s.valkey(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	cursor, _ := strconv.ParseUint(q.Get("cursor"), 10, 64)
	count, _ := strconv.Atoi(q.Get("count"))
	page, err := s.databases.Scan(r.Context(), d, q.Get("pattern"), q.Get("type"), cursor, count)
	if err != nil {
		s.databaseErr(w, "scan keys", err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleGetDatabaseKey(w http.ResponseWriter, r *http.Request) {
	d, ok := s.valkey(w, r)
	if !ok {
		return
	}
	v, err := s.databases.Get(r.Context(), d, r.URL.Query().Get("key"))
	if err != nil {
		s.databaseErr(w, "get key", err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleSetDatabaseKey(w http.ResponseWriter, r *http.Request) {
	d, ok := s.valkey(w, r)
	if !ok {
		return
	}
	var req dbs.Write
	if !decodeJSON(w, r, &req) {
		return
	}
	key := r.URL.Query().Get("key")
	if err := s.databases.Set(r.Context(), d, key, req); err != nil {
		s.databaseErr(w, "set key", err)
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "database:SetKey", dbSRN(d), map[string]any{"key": key, "type": req.Type, "replace": req.Replace})
	v, err := s.databases.Get(r.Context(), d, key)
	if err != nil {
		s.databaseErr(w, "get key", err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleDeleteDatabaseKey(w http.ResponseWriter, r *http.Request) {
	d, ok := s.valkey(w, r)
	if !ok {
		return
	}
	keys := r.URL.Query()["key"]
	if len(keys) == 0 || len(keys) > 1000 {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "give 1 to 1000 keys")
		return
	}
	n, err := s.databases.DeleteKeys(r.Context(), d, keys...)
	if err != nil {
		s.databaseErr(w, "delete keys", err)
		return
	}
	u, _ := currentUser(r.Context())
	s.audit(r, u.ID, "database:DeleteKey", dbSRN(d), map[string]any{"keys": keys})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": n})
}

func (s *Server) handleExpireDatabaseKey(w http.ResponseWriter, r *http.Request) {
	d, ok := s.valkey(w, r)
	if !ok {
		return
	}
	var req struct {
		TTLSeconds int64 `json:"ttlSeconds"` // -1 removes the expiry
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	key := r.URL.Query().Get("key")
	if err := s.databases.Expire(r.Context(), d, key, req.TTLSeconds); err != nil {
		s.databaseErr(w, "expire key", err)
		return
	}
	v, err := s.databases.Get(r.Context(), d, key)
	if err != nil {
		s.databaseErr(w, "get key", err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleDatabaseCommand(w http.ResponseWriter, r *http.Request) {
	d, ok := s.valkey(w, r)
	if !ok {
		return
	}
	var req struct {
		Args []string `json:"args"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	res, err := s.databases.Command(r.Context(), d, req.Args)
	u, _ := currentUser(r.Context())
	cmd := ""
	if len(req.Args) > 0 {
		cmd = strings.ToUpper(req.Args[0])
	}
	s.audit(r, u.ID, "database:RunCommand", dbSRN(d), map[string]any{"command": cmd, "ok": err == nil})
	if err != nil {
		s.databaseErr(w, "run command", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

func (s *Server) handleDatabaseInfo(w http.ResponseWriter, r *http.Request) {
	d, ok := s.valkey(w, r)
	if !ok {
		return
	}
	info, err := s.databases.InfoSections(r.Context(), d)
	if err != nil {
		s.databaseErr(w, "info", err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleDatabaseSlowlog(w http.ResponseWriter, r *http.Request) {
	d, ok := s.valkey(w, r)
	if !ok {
		return
	}
	items, err := s.databases.SlowLog(r.Context(), d)
	if err != nil {
		s.databaseErr(w, "slowlog", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
