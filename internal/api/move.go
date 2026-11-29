package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/move"
	"github.com/ridoysheikh/syncloud/internal/version"
)

// A planned move to a new server (Phase 29d). A person starts it here; the
// new server then talks to the handover routes with the move token.

// Mover hands the cluster over to a new server.
type Mover interface {
	Check(ctx context.Context) (move.Report, error)
	Start(ctx context.Context) (string, move.View, error)
	Cancel(ctx context.Context) error
	View() move.View
	ChangesBlocked() (string, bool)
	Authorize(token, receiver string) (move.View, error)
	// Copy has the move wait while the new server copies the databases, and
	// Positions are what its copies have to reach.
	Copy(ctx context.Context, receiver, address string) error
	Positions(ctx context.Context) (map[string]string, error)
	Prepare(ctx context.Context, receiver, address string) error
	Commit(ctx context.Context, receiver string) error
	Report(ctx context.Context, receiver, step, problem string) error
}

type moveView struct {
	// Move is null when none was ever started.
	Move *move.View `json:"move"`
	// Checks say what stands in the way; empty while a move is open.
	Checks move.Report `json:"checks"`
}

const installScript = "https://github.com/ridoysheikh/syncloud/releases/latest/download/install.sh"

var releaseVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

func (s *Server) requireMover(w http.ResponseWriter) bool {
	if s.mover == nil {
		writeError(w, http.StatusNotFound, CodeNotFound, "moving the cluster is not available")
		return false
	}
	return true
}

func (s *Server) moveError(w http.ResponseWriter, err error) {
	var checks *move.ChecksError
	switch {
	case errors.Is(err, move.ErrToken), errors.Is(err, move.ErrExpired):
		writeError(w, http.StatusUnauthorized, CodeUnauthorized, err.Error())
	case errors.Is(err, move.ErrOtherServer):
		writeError(w, http.StatusForbidden, CodeForbidden, err.Error())
	case errors.As(err, &checks), errors.Is(err, move.ErrOpen), errors.Is(err, move.ErrNotOpen),
		errors.Is(err, move.ErrSwitched), errors.Is(err, move.ErrFailedOver), errors.Is(err, move.ErrNoMove):
		writeError(w, http.StatusConflict, CodeConflict, err.Error())
	default:
		s.internalError(w, "move the cluster", err)
	}
}

func (s *Server) moveState(ctx context.Context) (moveView, error) {
	out := moveView{Checks: move.Report{Problems: []string{}, Warnings: []string{}}}
	v := s.mover.View()
	if v.ID != "" {
		out.Move = &v
	}
	if !v.Open() && v.State != move.Committed {
		var err error
		if out.Checks, err = s.mover.Check(ctx); err != nil {
			return out, err
		}
	}
	return out, nil
}

func (s *Server) handleGetMove(w http.ResponseWriter, r *http.Request) {
	if !s.requireMover(w) {
		return
	}
	out, err := s.moveState(r.Context())
	if err != nil {
		s.moveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// moveCommand is the one command run on the new server. The token is typed
// there: it is not part of it.
func (s *Server) moveCommand(r *http.Request) string {
	base := s.joinBase(r)
	args := "--move-from " + base
	if pin := s.joinPin(); pin != "" && strings.HasPrefix(base, "https://") {
		args += " --move-pin '" + pin + "'"
	}
	if releaseVersion.MatchString(version.Version) {
		args += " --version " + version.Version
	}
	return "curl -fsSL " + installScript + " | sudo bash -s -- " + args
}

func (s *Server) handleStartMove(w http.ResponseWriter, r *http.Request) {
	if !s.requireMover(w) {
		return
	}
	token, v, err := s.mover.Start(r.Context())
	if err != nil {
		s.moveError(w, err)
		return
	}
	p, _ := principal(r.Context())
	s.audit(r, p.User.ID, "backup:StartMove", "srn:syncloud:move/"+v.ID, nil)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"move": v, "token": token, "command": s.moveCommand(r)})
}

func (s *Server) handleCancelMove(w http.ResponseWriter, r *http.Request) {
	if !s.requireMover(w) {
		return
	}
	if err := s.mover.Cancel(r.Context()); err != nil {
		s.moveError(w, err)
		return
	}
	p, _ := principal(r.Context())
	s.audit(r, p.User.ID, "backup:CancelMove", "srn:syncloud:move/"+s.mover.View().ID, nil)
	out, err := s.moveState(r.Context())
	if err != nil {
		s.moveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handover checks the new server's token ("Authorization: Move <token>" and
// X-Move-Receiver) before a handover route runs.
func (s *Server) handover(next func(w http.ResponseWriter, r *http.Request, receiver string, v move.View)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.requireMover(w) {
			return
		}
		ip := clientIP(r)
		if s.moveLimiter.Blocked(ip, s.now()) {
			writeError(w, http.StatusTooManyRequests, CodeRateLimited, "too many attempts: wait a few minutes")
			return
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Move ")
		if !ok {
			token = ""
		}
		receiver := r.Header.Get("X-Move-Receiver")
		v, err := s.mover.Authorize(token, receiver)
		if err != nil {
			s.moveLimiter.Fail(ip, s.now())
			s.moveError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next(w, r, receiver, v)
	}
}

func (s *Server) writeHandover(w http.ResponseWriter, v move.View) {
	writeJSON(w, http.StatusOK, map[string]any{"move": v, "version": version.Version})
}

func (s *Server) handleGetMoveHandover(w http.ResponseWriter, r *http.Request, _ string, v move.View) {
	if v.State != move.Copying {
		s.writeHandover(w, v)
		return
	}
	// A database that cannot answer just now is asked again next time.
	positions, err := s.mover.Positions(r.Context())
	if err != nil {
		s.log.Warn("where the databases to copy are", "err", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"move": v, "version": version.Version, "positions": positions})
}

func (s *Server) handleCopyMoveHandover(w http.ResponseWriter, r *http.Request, receiver string, v move.View) {
	var req struct {
		Address string `json:"address"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.mover.Copy(r.Context(), receiver, clip(req.Address)); err != nil {
		s.moveError(w, err)
		return
	}
	s.audit(r, "", "backup:CopyForMove", "srn:syncloud:move/"+v.ID, map[string]any{"to": clip(req.Address), "from": clientIP(r)})
	s.writeHandover(w, s.mover.View())
}

// The backup is the one a person can download: useless without the recovery
// key. It is given out only while the move is open.
func (s *Server) handleGetMoveHandoverBackup(w http.ResponseWriter, r *http.Request, _ string, v move.View) {
	if !v.Open() {
		s.moveError(w, move.ErrNotOpen)
		return
	}
	if !s.requireBackups(w) {
		return
	}
	var b bytes.Buffer
	if err := s.backups.WriteBundle(r.Context(), &b); err != nil {
		s.internalError(w, "back the controller up for the move", err)
		return
	}
	s.audit(r, "", "backup:DownloadForMove", "srn:syncloud:move/"+v.ID, map[string]any{"from": clientIP(r)})
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(b.Bytes())
}

func (s *Server) handlePrepareMoveHandover(w http.ResponseWriter, r *http.Request, receiver string, v move.View) {
	var req struct {
		Address string `json:"address"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.mover.Prepare(r.Context(), receiver, clip(req.Address)); err != nil {
		// Something busy after the copying: told apart, so that the new server
		// keeps its copies and asks again.
		if checks := new(move.ChecksError); errors.As(err, &checks) {
			writeError(w, http.StatusUnprocessableEntity, CodeConflict, err.Error())
			return
		}
		s.moveError(w, err)
		return
	}
	s.audit(r, "", "backup:PrepareMove", "srn:syncloud:move/"+v.ID, map[string]any{"to": clip(req.Address), "from": clientIP(r)})
	s.writeHandover(w, s.mover.View())
}

func (s *Server) handleCommitMoveHandover(w http.ResponseWriter, r *http.Request, receiver string, v move.View) {
	if err := s.mover.Commit(r.Context(), receiver); err != nil {
		s.moveError(w, err)
		return
	}
	s.audit(r, "", "backup:CommitMove", "srn:syncloud:move/"+v.ID, map[string]any{"from": clientIP(r)})
	s.writeHandover(w, s.mover.View())
}

func (s *Server) handleReportMoveHandover(w http.ResponseWriter, r *http.Request, receiver string, _ move.View) {
	var req struct {
		Step    string `json:"step"`
		Problem string `json:"problem"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.mover.Report(r.Context(), receiver, clip(req.Step), clip(req.Problem)); err != nil {
		s.moveError(w, err)
		return
	}
	s.writeHandover(w, s.mover.View())
}

// clip keeps what the new server says short enough to store and show.
func clip(s string) string {
	if len(s) > 500 {
		s = strings.ToValidUTF8(s[:500], "")
	}
	return s
}

// duringMove are the changes still allowed while a move is under way.
var duringMove = map[string]bool{
	"/api/v1/auth/login": true, "/api/v1/auth/logout": true,
	"/api/v1/auth/device": true, "/api/v1/auth/device/token": true,
}

// blockChanges refuses changes while the cluster moves: one made after the
// final backup would be lost.
func (s *Server) blockChanges(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		reading := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
		if s.mover != nil && !reading && strings.HasPrefix(path, "/api/") && !duringMove[path] &&
			path != "/api/v1/cluster-move" && !strings.HasPrefix(path, "/api/v1/cluster-move/") {
			if reason, blocked := s.mover.ChangesBlocked(); blocked {
				writeError(w, http.StatusConflict, CodeConflict, reason)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
