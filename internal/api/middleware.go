package api

import (
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.log.Debug("http", "method", r.Method, "path", r.URL.Path, "status", rec.status, "dur", time.Since(start))
	})
}

// confirmed holds back the answer to a change until a standby controller has
// it: what was reported as done must not vanish with this server.
func (s *Server) confirmed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /mcp is all POSTs; what it changes is confirmed by the call that changes it.
		if s.confirm == nil || r.URL.Path == "/mcp" || r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		cw := &confirmWriter{ResponseWriter: w, confirm: func() { s.confirm(r.Context()) }}
		next.ServeHTTP(cw, r)
		cw.answer(http.StatusOK) // a handler that wrote nothing
	})
}

// confirmWriter confirms once, before the first byte of a successful answer.
type confirmWriter struct {
	http.ResponseWriter
	confirm  func()
	answered bool
}

func (w *confirmWriter) answer(status int) {
	if w.answered || status < 200 {
		return
	}
	w.answered = true
	if status < 400 {
		w.confirm()
	}
}

func (w *confirmWriter) WriteHeader(code int) {
	w.answer(code)
	w.ResponseWriter.WriteHeader(code)
}

func (w *confirmWriter) Write(b []byte) (int, error) {
	w.answer(http.StatusOK)
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the real writer.
func (w *confirmWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController (used by the WebSocket upgrade) reach the real writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.log.Error("panic", "path", r.URL.Path, "panic", v, "stack", string(debug.Stack()))
				writeError(w, http.StatusInternalServerError, CodeInternal, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// checkOrigin rejects cross-site state-changing requests (CSRF protection for
// cookie sessions). Requests without an Origin header (CLI, curl) pass; they
// can't carry the session cookie from a browser on another site.
func checkOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet, r.Method == http.MethodHead, r.Method == http.MethodOptions:
		// These take no cookies, so another site gains nothing by calling them.
		case r.URL.Path == "/mcp", r.URL.Path == "/oauth/token", r.URL.Path == "/oauth/register":
		default:
			if o := r.Header.Get("Origin"); o != "" {
				u, err := url.Parse(o)
				if err != nil || u.Host != r.Host {
					writeError(w, http.StatusForbidden, CodeInvalidOrigin, "cross-origin request rejected")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// clientIP trusts X-Forwarded-For only from loopback (Traefik), which appends the
// real address last.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if fromLocalProxy(host) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); net.ParseIP(ip) != nil {
				return ip
			}
		}
	}
	return host
}

func fromLocalProxy(peer string) bool {
	ip := net.ParseIP(peer)
	return ip != nil && ip.IsLoopback()
}

func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return fromLocalProxy(host) && r.Header.Get("X-Forwarded-Proto") == "https"
}

// audit records an action. The credential used (session, token or access key)
// is added automatically for authenticated requests.
func (s *Server) audit(r *http.Request, actorID, action, resource string, detail map[string]any) {
	if p, ok := principal(r.Context()); ok {
		if detail == nil {
			detail = map[string]any{}
		}
		detail["credType"] = p.CredType
		if p.CredID != "" {
			detail["credId"] = p.CredID
		}
		if p.CredType == CredMCP {
			detail["via"], detail["client"] = "mcp", p.Agent
			if p.Approval != "" {
				detail["approval"] = p.Approval
			}
		}
	}
	err := s.store.WriteAudit(r.Context(), store.AuditEvent{
		At: s.now(), ActorID: actorID, Action: action, Resource: resource,
		IP: clientIP(r), UserAgent: r.UserAgent(), Detail: detail,
	})
	if err != nil {
		s.log.Error("write audit event", "action", action, "err", err)
	}
}
