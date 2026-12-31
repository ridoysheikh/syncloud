package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"

	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/mcp"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/version"
)

const (
	mcpRequestTTL = 15 * time.Minute
	mcpMaxPending = 20
	mcpMaxWindow  = 10 // minutes
)

// The principal of a call SynCloud makes to itself for an agent. The key is
// private, so nothing arriving over the network can carry one.
const invokeKey ctxKey = principalKey + 100

type originKey struct{}

// mcpHandler serves /mcp. Only its own bearer tokens open it, never cookies.
func (s *Server) mcpHandler() http.Handler {
	tools := mcp.NewHandler(mcpBackend{s}, mcp.NewCatalog(OpenAPISpec), version.Version)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), originKey{}, origin(r))
		sdkauth.RequireBearerToken(s.verifyMCPToken, &sdkauth.RequireBearerTokenOptions{
			ResourceMetadataURL: origin(r) + "/.well-known/oauth-protected-resource/mcp",
		})(tools).ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) verifyMCPToken(ctx context.Context, token string, r *http.Request) (*sdkauth.TokenInfo, error) {
	now := s.now()
	if !strings.HasPrefix(token, mcpAccessPref) {
		return nil, sdkauth.ErrInvalidToken
	}
	c, err := s.store.MCPConnectionByAccess(ctx, auth.HashToken(token), now)
	if errors.Is(err, store.ErrNotFound) {
		return nil, sdkauth.ErrInvalidToken
	} else if err != nil {
		return nil, err
	}
	u, err := s.userFor(ctx, c.UserID)
	var af authFailure
	if errors.As(err, &af) {
		return nil, sdkauth.ErrInvalidToken
	} else if err != nil {
		return nil, err
	}
	ip := clientIP(r)
	if now.Sub(c.LastUsedAt) >= touchEvery || c.LastIP != ip {
		if err := s.store.TouchMCPConnection(ctx, c.ID, ip, now); err != nil {
			s.log.Warn("touch MCP connection", "err", err)
		}
	}
	o, _ := ctx.Value(originKey{}).(string)
	if o == "" {
		o = origin(r)
	}
	return &sdkauth.TokenInfo{UserID: c.UserID, Expiration: c.AccessExpires, Scopes: []string{"mcp"}, Extra: map[string]any{
		mcp.ConnKey: mcp.Conn{ID: c.ID, Client: c.ClientName, IP: ip, Origin: o, UserID: c.UserID, User: u.Email,
			Projects: c.Projects, Logs: c.Logs},
	}}, nil
}

// memResponse keeps the answer of a call made in-process.
type memResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (m *memResponse) Header() http.Header         { return m.header }
func (m *memResponse) Write(b []byte) (int, error) { return m.body.Write(b) }
func (m *memResponse) WriteHeader(status int)      { m.status = status }

// invoke sends a call through the whole API as the connection's person, so
// permissions, quotas, validation and the audit log apply as they do to them.
func (s *Server) invoke(ctx context.Context, p Principal, ip, origin string, call mcp.Call) (int, []byte, error) {
	target := origin + call.Path
	if q := call.Query.Encode(); q != "" {
		target += "?" + q
	}
	req, err := http.NewRequestWithContext(context.WithValue(ctx, invokeKey, p), call.Method, target, bytes.NewReader(call.Body))
	if err != nil {
		return 0, nil, err
	}
	req.RemoteAddr = net.JoinHostPort(ip, "0")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "mcp: "+p.Agent)
	res := &memResponse{header: http.Header{}, status: http.StatusOK}
	s.handler.ServeHTTP(res, req)
	return res.status, res.body.Bytes(), nil
}

func (s *Server) agentPrincipal(ctx context.Context, c store.MCPConnection) (Principal, error) {
	u, err := s.userFor(ctx, c.UserID)
	if err != nil {
		return Principal{}, err
	}
	p := s.principalFor(u, CredMCP, c.ID)
	p.MFA, p.Agent, p.Projects = c.MFA, c.ClientName, c.Projects
	return p, nil
}

// ── what the tools ask for ──────────────────────────────────────────────────

type mcpBackend struct{ s *Server }

func (b mcpBackend) connection(ctx context.Context, c mcp.Conn) (store.MCPConnection, error) {
	if !b.s.mcpLimiter.Allow(c.ID, b.s.now()) {
		return store.MCPConnection{}, errors.New("too many calls; wait a minute")
	}
	conn, err := b.s.store.MCPConnection(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return conn, errors.New("this connection was revoked")
	}
	return conn, err
}

func (b mcpBackend) Read(ctx context.Context, c mcp.Conn, call mcp.Call) (int, []byte, error) {
	conn, err := b.connection(ctx, c)
	if err != nil {
		return 0, nil, err
	}
	p, err := b.s.agentPrincipal(ctx, conn)
	if err != nil {
		return 0, nil, err
	}
	return b.s.invoke(ctx, p, c.IP, c.Origin, call)
}

func (b mcpBackend) Info(ctx context.Context, c mcp.Conn) (any, error) {
	conn, err := b.connection(ctx, c)
	if err != nil {
		return nil, err
	}
	info := map[string]any{"user": c.User, "client": c.Client, "projects": c.Projects, "logs": c.Logs,
		"approval": "every change is approved in the browser; deletes and access changes each time"}
	if conn.WindowIP == c.IP && conn.WindowUntil.After(b.s.now()) {
		info["changesRunWithoutAskingUntil"] = conn.WindowUntil
	}
	return info, nil
}

func (b mcpBackend) Propose(ctx context.Context, c mcp.Conn, p mcp.Proposal) (mcp.Approval, error) {
	s := b.s
	conn, err := b.connection(ctx, c)
	if err != nil {
		return mcp.Approval{}, err
	}
	now := s.now()
	n, err := s.store.CountPendingMCPRequests(ctx, conn.ID, mcp.Pending, now)
	if err != nil {
		return mcp.Approval{}, err
	}
	if n >= mcpMaxPending {
		return mcp.Approval{}, errors.New("too many changes are waiting for approval")
	}
	q := store.MCPRequest{ID: auth.NewID("req_"), ConnectionID: conn.ID, UserID: conn.UserID, Op: p.Op, Method: p.Method, Path: p.Path,
		Query: p.Query.Encode(), Merge: p.Merge, Confirm: p.Confirm, Summary: p.Summary, Status: mcp.Pending, IP: c.IP,
		CreatedAt: now, ExpiresAt: now.Add(mcpRequestTTL)}
	q.Body = s.secrets.Seal(p.Body, []byte(q.ID))
	if err := s.store.CreateMCPRequest(ctx, q); err != nil {
		return mcp.Approval{}, err
	}
	// Inside the window the person opened, from the address they opened it for.
	if !q.Confirm && conn.WindowIP == c.IP && conn.WindowUntil.After(now) {
		if q, err = s.runRequest(ctx, conn, q, c.Origin); err != nil {
			return mcp.Approval{}, err
		}
	}
	return s.approval(q, c.Origin)
}

func (b mcpBackend) Await(ctx context.Context, c mcp.Conn, id string, wait time.Duration) (mcp.Approval, error) {
	s := b.s
	if _, err := b.connection(ctx, c); err != nil {
		return mcp.Approval{}, err
	}
	deadline := time.After(wait)
	for {
		q, err := s.store.MCPRequest(ctx, id)
		if errors.Is(err, store.ErrNotFound) || err == nil && q.ConnectionID != c.ID {
			return mcp.Approval{}, errors.New("no such change")
		} else if err != nil {
			return mcp.Approval{}, err
		}
		if st := s.requestStatus(q); st != mcp.Pending && st != mcp.Approved {
			return s.approval(q, c.Origin)
		}
		select {
		case <-ctx.Done():
			return mcp.Approval{}, ctx.Err()
		case <-deadline:
			return s.approval(q, c.Origin)
		case <-time.After(time.Second):
		}
	}
}

func (s *Server) requestStatus(q store.MCPRequest) string {
	if q.Status == mcp.Pending && !q.ExpiresAt.After(s.now()) {
		return mcp.Expired
	}
	return q.Status
}

func (s *Server) approval(q store.MCPRequest, origin string) (mcp.Approval, error) {
	a := mcp.Approval{ID: q.ID, Op: q.Op, Status: s.requestStatus(q), Summary: q.Summary, HTTPStatus: q.HTTPStatus}
	if a.Status == mcp.Pending {
		a.URL = origin + "/approve/" + q.ID
	}
	if len(q.Result) > 0 {
		var err error
		if a.Result, err = s.secrets.Open(q.Result, []byte(q.ID)); err != nil {
			return a, err
		}
	}
	return a, nil
}

// runRequest runs a change once: only the call that takes it out of pending.
func (s *Server) runRequest(ctx context.Context, conn store.MCPConnection, q store.MCPRequest, origin string) (store.MCPRequest, error) {
	ok, err := s.store.DecideMCPRequest(ctx, q.ID, mcp.Pending, mcp.Approved, s.now())
	if err != nil || !ok {
		return q, cmpErr(err, errDecided)
	}
	// Run to the end even if whoever approved goes away.
	ctx = context.WithoutCancel(ctx)
	status, body, err := s.execute(ctx, conn, q, origin)
	if err != nil {
		status = http.StatusInternalServerError
		body, _ = json.Marshal(map[string]apiError{"error": {Code: CodeInternal, Message: err.Error()}})
		s.log.Error("run agent change", "request", q.ID, "err", err)
	}
	q.Status, q.HTTPStatus = mcp.Done, status
	if status >= 400 {
		q.Status = mcp.Failed
	}
	q.Result = nil
	if len(body) > 0 {
		q.Result = s.secrets.Seal(body, []byte(q.ID))
	}
	return q, s.store.FinishMCPRequest(ctx, q.ID, q.Status, q.HTTPStatus, q.Result)
}

var errDecided = errors.New("this change was already decided or has expired")

func cmpErr(err, other error) error {
	if err != nil {
		return err
	}
	return other
}

func (s *Server) requestCall(q store.MCPRequest) (mcp.Call, error) {
	body, err := s.secrets.Open(q.Body, []byte(q.ID))
	if err != nil {
		return mcp.Call{}, err
	}
	query, err := url.ParseQuery(q.Query)
	return mcp.Call{Op: q.Op, Method: q.Method, Path: q.Path, Query: query, Body: body}, err
}

func (s *Server) execute(ctx context.Context, conn store.MCPConnection, q store.MCPRequest, origin string) (int, []byte, error) {
	p, err := s.agentPrincipal(ctx, conn)
	if err != nil {
		return 0, nil, err
	}
	p.Approval = q.ID
	call, err := s.requestCall(q)
	if err != nil {
		return 0, nil, err
	}
	if q.Merge {
		current, status, err := s.currentDocument(ctx, p, q, origin)
		if err != nil || status != 0 {
			return status, current, err
		}
		if call.Body, err = mcp.MergePatch(current, call.Body); err != nil {
			return 0, nil, err
		}
	}
	return s.invoke(ctx, p, q.IP, origin, call)
}

// currentDocument reads what a patch applies to, in the shape the change takes
// it. A non-zero status is the read's refusal.
func (s *Server) currentDocument(ctx context.Context, p Principal, q store.MCPRequest, origin string) ([]byte, int, error) {
	status, body, err := s.invoke(ctx, p, q.IP, origin, mcp.Call{Method: http.MethodGet, Path: q.Path})
	switch {
	case err != nil:
		return nil, 0, err
	case status == http.StatusNotFound:
		return []byte("{}"), 0, nil // it is being created
	case status >= 400:
		return body, status, nil
	}
	var doc struct {
		Spec      map[string]any `json:"spec"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, 0, fmt.Errorf("read the current document: %w", err)
	}
	var out any = doc.Spec
	switch q.Op {
	case "setSharedVariables":
		out = map[string]any{"variables": doc.Variables}
	case "applyService":
		// Set by the platform, not part of what is applied.
		for _, k := range []string{"sharedEnv", "imageDigest", "s3", "redeployedAt"} {
			delete(doc.Spec, k)
		}
	}
	current, err := json.Marshal(out)
	return current, 0, err
}

// ── the person's side ───────────────────────────────────────────────────────

type mcpConnectionView struct {
	ID          string     `json:"id"`
	Client      string     `json:"client"`
	Projects    []string   `json:"projects"`
	Logs        bool       `json:"logs"`
	CreatedAt   time.Time  `json:"createdAt"`
	LastUsedAt  time.Time  `json:"lastUsedAt"`
	LastIP      string     `json:"lastIp"`
	WindowUntil *time.Time `json:"windowUntil"`
}

func (s *Server) handleListMCPConnections(w http.ResponseWriter, r *http.Request) {
	p, _ := principal(r.Context())
	list, err := s.store.ListMCPConnections(r.Context(), p.User.ID, s.now())
	if err != nil {
		s.internalError(w, "list MCP connections", err)
		return
	}
	items := make([]mcpConnectionView, len(list))
	for i, c := range list {
		items[i] = mcpConnectionView{ID: c.ID, Client: c.ClientName, Projects: c.Projects, Logs: c.Logs, CreatedAt: c.CreatedAt,
			LastUsedAt: c.LastUsedAt, LastIP: c.LastIP}
		if c.WindowUntil.After(s.now()) {
			items[i].WindowUntil = &c.WindowUntil
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "url": origin(r) + "/mcp"})
}

// ownConnection answers 404 for anyone else's.
func (s *Server) ownConnection(w http.ResponseWriter, r *http.Request) (store.MCPConnection, bool) {
	p, _ := principal(r.Context())
	c, err := s.store.MCPConnection(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) || err == nil && c.UserID != p.User.ID {
		writeError(w, http.StatusNotFound, CodeNotFound, "no such connection")
		return c, false
	} else if err != nil {
		s.internalError(w, "get MCP connection", err)
		return c, false
	}
	return c, true
}

func (s *Server) handleRevokeMCPConnection(w http.ResponseWriter, r *http.Request) {
	c, ok := s.ownConnection(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteMCPConnection(r.Context(), c.ID); err != nil {
		s.internalError(w, "delete MCP connection", err)
		return
	}
	s.audit(r, c.UserID, "mcp:RevokeConnection", "srn:syncloud:mcp/"+c.ID, map[string]any{"client": c.ClientName})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleEndMCPWindow(w http.ResponseWriter, r *http.Request) {
	c, ok := s.ownConnection(w, r)
	if !ok {
		return
	}
	if err := s.store.SetMCPWindow(r.Context(), c.ID, "", time.Time{}); err != nil {
		s.internalError(w, "end MCP window", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type mcpRequestView struct {
	ID         string          `json:"id"`
	Operation  string          `json:"operation"`
	Summary    string          `json:"summary"`
	Status     string          `json:"status"`
	Client     string          `json:"client"`
	Confirm    bool            `json:"confirm"`
	CreatedAt  time.Time       `json:"createdAt"`
	ExpiresAt  time.Time       `json:"expiresAt"`
	Method     string          `json:"method"`
	Path       string          `json:"path"`
	Query      string          `json:"query"`
	Merge      bool            `json:"merge"`
	IP         string          `json:"ip"`
	Body       json.RawMessage `json:"body,omitempty"`
	HTTPStatus int             `json:"httpStatus,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
}

// requestView is what the person sees: everything, unfiltered. Body and result
// are left out of listings.
func (s *Server) requestView(q store.MCPRequest, client string, full bool) (mcpRequestView, error) {
	v := mcpRequestView{ID: q.ID, Operation: q.Op, Summary: q.Summary, Status: s.requestStatus(q), Client: client, Confirm: q.Confirm,
		CreatedAt: q.CreatedAt, ExpiresAt: q.ExpiresAt, Method: q.Method, Path: q.Path, Query: q.Query, Merge: q.Merge, IP: q.IP,
		HTTPStatus: q.HTTPStatus}
	if !full {
		return v, nil
	}
	call, err := s.requestCall(q)
	if err != nil {
		return v, err
	}
	if json.Valid(call.Body) {
		v.Body = call.Body
	}
	a, err := s.approval(q, "")
	if err != nil {
		return v, err
	}
	if json.Valid(a.Result) {
		v.Result = a.Result
	}
	return v, nil
}

func (s *Server) handleListMCPRequests(w http.ResponseWriter, r *http.Request) {
	p, _ := principal(r.Context())
	list, err := s.store.ListMCPRequests(r.Context(), p.User.ID, 100)
	if err != nil {
		s.internalError(w, "list MCP requests", err)
		return
	}
	conns, err := s.store.ListMCPConnections(r.Context(), p.User.ID, s.now())
	if err != nil {
		s.internalError(w, "list MCP connections", err)
		return
	}
	names := map[string]string{}
	for _, c := range conns {
		names[c.ID] = c.ClientName
	}
	items := make([]mcpRequestView, 0, len(list))
	for _, q := range list {
		v, err := s.requestView(q, names[q.ConnectionID], false)
		if err != nil {
			s.internalError(w, "view MCP request", err)
			return
		}
		items = append(items, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// ownRequest loads the caller's request and the connection that made it.
func (s *Server) ownRequest(w http.ResponseWriter, r *http.Request) (store.MCPRequest, store.MCPConnection, bool) {
	p, _ := principal(r.Context())
	q, err := s.store.MCPRequest(r.Context(), r.PathValue("id"))
	var c store.MCPConnection
	if err == nil && q.UserID == p.User.ID {
		c, err = s.store.MCPConnection(r.Context(), q.ConnectionID)
	} else if err == nil {
		err = store.ErrNotFound
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, CodeNotFound, "no such request")
		return q, c, false
	} else if err != nil {
		s.internalError(w, "get MCP request", err)
		return q, c, false
	}
	return q, c, true
}

func (s *Server) answerRequest(w http.ResponseWriter, q store.MCPRequest, c store.MCPConnection) {
	v, err := s.requestView(q, c.ClientName, true)
	if err != nil {
		s.internalError(w, "view MCP request", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleGetMCPRequest(w http.ResponseWriter, r *http.Request) {
	if q, c, ok := s.ownRequest(w, r); ok {
		s.answerRequest(w, q, c)
	}
}

// decidable is the person, in their browser, on a request still waiting.
func (s *Server) decidable(w http.ResponseWriter, r *http.Request) (store.MCPRequest, store.MCPConnection, bool) {
	if p, _ := principal(r.Context()); p.CredType != CredSession {
		writeError(w, http.StatusForbidden, CodeForbidden, "approve changes from the dashboard")
		return store.MCPRequest{}, store.MCPConnection{}, false
	}
	q, c, ok := s.ownRequest(w, r)
	if ok && s.requestStatus(q) != mcp.Pending {
		writeError(w, http.StatusConflict, CodeConflict, errDecided.Error())
		return q, c, false
	}
	return q, c, ok
}

func (s *Server) handleApproveMCPRequest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RememberMinutes int `json:"rememberMinutes"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.RememberMinutes < 0 || req.RememberMinutes > mcpMaxWindow {
		writeError(w, http.StatusBadRequest, CodeBadRequest, fmt.Sprintf("rememberMinutes is 0 to %d", mcpMaxWindow))
		return
	}
	q, c, ok := s.decidable(w, r)
	if !ok {
		return
	}
	s.audit(r, c.UserID, "mcp:ApproveChange", "srn:syncloud:mcp/"+c.ID,
		map[string]any{"client": c.ClientName, "approval": q.ID, "change": q.Summary, "rememberMinutes": req.RememberMinutes})
	q, err := s.runRequest(r.Context(), c, q, origin(r))
	if errors.Is(err, errDecided) {
		writeError(w, http.StatusConflict, CodeConflict, err.Error())
		return
	} else if err != nil {
		s.internalError(w, "run agent change", err)
		return
	}
	if req.RememberMinutes > 0 {
		until := s.now().Add(time.Duration(req.RememberMinutes) * time.Minute)
		if err := s.store.SetMCPWindow(r.Context(), c.ID, q.IP, until); err != nil {
			s.internalError(w, "open MCP window", err)
			return
		}
	}
	s.answerRequest(w, q, c)
}

func (s *Server) handleDenyMCPRequest(w http.ResponseWriter, r *http.Request) {
	q, c, ok := s.decidable(w, r)
	if !ok {
		return
	}
	if done, err := s.store.DecideMCPRequest(r.Context(), q.ID, mcp.Pending, mcp.Denied, s.now()); err != nil {
		s.internalError(w, "deny MCP request", err)
		return
	} else if !done {
		writeError(w, http.StatusConflict, CodeConflict, errDecided.Error())
		return
	}
	q.Status = mcp.Denied
	s.audit(r, c.UserID, "mcp:DenyChange", "srn:syncloud:mcp/"+c.ID,
		map[string]any{"client": c.ClientName, "approval": q.ID, "change": q.Summary})
	s.answerRequest(w, q, c)
}
