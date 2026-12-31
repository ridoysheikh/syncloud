package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/domain"
	"github.com/ridoysheikh/syncloud/internal/store"
)

const (
	mcpAccessTTL  = 10 * time.Minute
	mcpCodeTTL    = 2 * time.Minute
	mcpAccessPref = "syn_mcpa_"
)

func origin(r *http.Request) string {
	if isHTTPS(r) {
		return "https://" + r.Host
	}
	return "http://" + r.Host
}

func (s *Server) handleResourceMetadata(w http.ResponseWriter, r *http.Request) {
	o := origin(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"resource": o + "/mcp", "resource_name": "SynCloud", "authorization_servers": []string{o},
		"bearer_methods_supported": []string{"header"}, "scopes_supported": []string{"mcp"},
	})
}

func (s *Server) handleAuthServerMetadata(w http.ResponseWriter, r *http.Request) {
	o := origin(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer": o, "authorization_endpoint": o + "/connect", "token_endpoint": o + "/oauth/token",
		"registration_endpoint": o + "/oauth/register", "scopes_supported": []string{"mcp"},
		"response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"none"},
		"client_id_metadata_document_supported": true, "authorization_response_iss_parameter_supported": true,
	})
}

func oauthError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, map[string]string{"error": code, "error_description": description})
}

// ── clients ─────────────────────────────────────────────────────────────────

func isLoopbackHost(h string) bool { return h == "localhost" || h == "127.0.0.1" || h == "::1" }

// validRedirect allows https, http to this machine, and apps' own schemes.
func validRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Fragment != "" || u.User != nil || len(raw) > 500 {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return u.Host != ""
	case "http":
		return isLoopbackHost(u.Hostname())
	case "javascript", "data", "file", "vbscript", "blob", "about":
		return false
	}
	return true
}

// redirectAllowed matches exactly, except that a local app listens on
// whatever port it gets (RFC 8252).
func redirectAllowed(registered []string, got string) bool {
	if !validRedirect(got) {
		return false
	}
	g, _ := url.Parse(got)
	return slices.ContainsFunc(registered, func(r string) bool {
		if r == got {
			return true
		}
		u, err := url.Parse(r)
		return err == nil && u.Scheme == "http" && g.Scheme == "http" && isLoopbackHost(u.Hostname()) &&
			u.Hostname() == g.Hostname() && u.EscapedPath() == g.EscapedPath() && u.RawQuery == g.RawQuery
	})
}

func clientName(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name))
	if r := []rune(name); len(r) > 80 {
		name = string(r[:80])
	}
	if name == "" {
		return "MCP client"
	}
	return name
}

func validRedirects(uris []string) bool {
	return len(uris) > 0 && len(uris) <= 10 && !slices.ContainsFunc(uris, func(u string) bool { return !validRedirect(u) })
}

// handleRegisterClient is dynamic client registration (RFC 7591).
func (s *Server) handleRegisterClient(w http.ResponseWriter, r *http.Request) {
	now := s.now()
	if !s.registerLimiter.Allow(clientIP(r), now) {
		oauthError(w, http.StatusTooManyRequests, "slow_down", "too many registrations, try again later")
		return
	}
	var req struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "invalid JSON")
		return
	}
	if !validRedirects(req.RedirectURIs) {
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "give 1 to 10 redirect URIs: https, http to localhost, or an app scheme")
		return
	}
	c := store.MCPClient{ID: auth.NewID("mcpc_"), Name: clientName(req.ClientName), RedirectURIs: req.RedirectURIs}
	if err := s.store.CreateMCPClient(r.Context(), c, now); err != nil {
		s.internalError(w, "register MCP client", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id": c.ID, "client_name": c.Name, "redirect_uris": c.RedirectURIs, "token_endpoint_auth_method": "none",
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
	})
}

// publicHTTPClient fetches addresses that strangers give: only the internet,
// never this server or its private network.
func publicHTTPClient() *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		if !domain.IsPublic(ap.Addr().Unmap()) {
			return errors.New("not a public address")
		}
		return nil
	}}
	return &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 5 * time.Second, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// mcpClient resolves a client ID: an https URL of its metadata document
// (Client ID Metadata Documents), or one that registered here.
func (s *Server) mcpClient(ctx context.Context, id string) (store.MCPClient, error) {
	if !strings.HasPrefix(id, "https://") {
		c, err := s.store.MCPClient(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return c, errors.New("this client is not registered; connect the agent again")
		}
		return c, err
	}
	c := store.MCPClient{ID: id}
	u, err := url.Parse(id)
	if err != nil || u.Host == "" || u.Path == "" || u.Path == "/" || u.Fragment != "" || u.User != nil || len(id) > 500 {
		return c, errors.New("the client ID is not a metadata document address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return c, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := s.clientDocs.Do(req)
	if err != nil {
		return c, fmt.Errorf("could not read the client's metadata document: %v", err)
	}
	defer res.Body.Close()
	var doc struct {
		ClientID     string   `json:"client_id"`
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&doc) != nil {
		return c, fmt.Errorf("the client's metadata document could not be read (%d)", res.StatusCode)
	}
	if doc.ClientID != id || !validRedirects(doc.RedirectURIs) {
		return c, errors.New("the client's metadata document does not match its address")
	}
	c.Name, c.RedirectURIs = clientName(doc.ClientName), doc.RedirectURIs
	return c, nil
}

// ── consent ─────────────────────────────────────────────────────────────────

// authRequest is what a client put in the authorization URL.
type authRequest struct {
	ClientID            string `json:"clientId"`
	RedirectURI         string `json:"redirectUri"`
	ResponseType        string `json:"responseType"`
	CodeChallenge       string `json:"codeChallenge"`
	CodeChallengeMethod string `json:"codeChallengeMethod"`
	State               string `json:"state"`
	Resource            string `json:"resource"`
}

// checkAuthRequest answers the request itself when it cannot be allowed.
// Nothing is redirected then: the address is not to be trusted yet.
func (s *Server) checkAuthRequest(w http.ResponseWriter, r *http.Request, a authRequest) (store.MCPClient, bool) {
	p, _ := principal(r.Context())
	if p.CredType != CredSession {
		writeError(w, http.StatusForbidden, CodeForbidden, "connect agents from the dashboard")
		return store.MCPClient{}, false
	}
	bad := func(msg string) (store.MCPClient, bool) {
		writeError(w, http.StatusBadRequest, CodeBadRequest, msg)
		return store.MCPClient{}, false
	}
	c, err := s.mcpClient(r.Context(), a.ClientID)
	if err != nil {
		return bad(err.Error())
	}
	switch {
	case !redirectAllowed(c.RedirectURIs, a.RedirectURI):
		return bad("the redirect address is not one this client registered")
	case a.ResponseType != "code":
		return bad("only response_type=code is supported")
	case a.CodeChallengeMethod != "S256" || len(a.CodeChallenge) != 43:
		return bad("the client must use PKCE with S256")
	case a.Resource != "" && strings.TrimSuffix(a.Resource, "/") != origin(r)+"/mcp":
		return bad("this request is for another server: " + a.Resource)
	}
	return c, true
}

func (s *Server) handleGetMCPAuthorization(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	a := authRequest{ClientID: q.Get("client_id"), RedirectURI: q.Get("redirect_uri"), ResponseType: q.Get("response_type"),
		CodeChallenge: q.Get("code_challenge"), CodeChallengeMethod: q.Get("code_challenge_method"), Resource: q.Get("resource")}
	c, ok := s.checkAuthRequest(w, r, a)
	if !ok {
		return
	}
	// A registered client chose its own name; a document's address is real.
	var host string
	if strings.HasPrefix(c.ID, "https://") {
		u, _ := url.Parse(c.ID)
		host = u.Host
	}
	writeJSON(w, http.StatusOK, map[string]string{"client": c.Name, "clientHost": host, "redirectUri": a.RedirectURI})
}

func (s *Server) handleApproveMCPAuthorization(w http.ResponseWriter, r *http.Request) {
	var req struct {
		authRequest
		Deny     bool     `json:"deny"`
		Projects []string `json:"projects"`
		Logs     bool     `json:"logs"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	c, ok := s.checkAuthRequest(w, r, req.authRequest)
	if !ok {
		return
	}
	p, _ := principal(r.Context())
	back := func(params map[string]string) {
		u, _ := url.Parse(req.RedirectURI)
		q := u.Query()
		for k, v := range params {
			q.Set(k, v)
		}
		if req.State != "" {
			q.Set("state", req.State)
		}
		q.Set("iss", origin(r))
		u.RawQuery = q.Encode()
		writeJSON(w, http.StatusOK, map[string]string{"redirectUrl": u.String()})
	}
	if req.Deny {
		back(map[string]string{"error": "access_denied"})
		return
	}
	for _, name := range req.Projects {
		if _, err := s.store.ProjectByName(r.Context(), name); err != nil {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "no such project: "+name)
			return
		}
	}
	now := s.now()
	code := auth.NewToken("syn_mcpc_")
	projects := slices.Clone(req.Projects)
	slices.Sort(projects)
	if err := s.store.CreateMCPCode(r.Context(), store.MCPCode{
		MCPConsent: store.MCPConsent{UserID: p.User.ID, ClientID: c.ID, ClientName: c.Name, Projects: slices.Compact(projects), Logs: req.Logs, MFA: p.MFA},
		Hash:       auth.HashToken(code), RedirectURI: req.RedirectURI, Challenge: req.CodeChallenge, ExpiresAt: now.Add(mcpCodeTTL),
	}, now); err != nil {
		s.internalError(w, "create MCP code", err)
		return
	}
	s.audit(r, p.User.ID, "mcp:ConnectAgent", "srn:syncloud:user/"+p.User.ID,
		map[string]any{"client": c.Name, "projects": projects, "logs": req.Logs})
	back(map[string]string{"code": code})
}

// ── tokens ──────────────────────────────────────────────────────────────────

func (s *Server) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "send a form")
		return
	}
	now := s.now()
	ip := clientIP(r)
	if s.tokenLimiter.Blocked(ip, now) {
		oauthError(w, http.StatusTooManyRequests, "slow_down", "too many failed requests, try again later")
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		s.exchangeMCPCode(w, r, now, ip)
	case "refresh_token":
		s.refreshMCPToken(w, r, now, ip)
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "use authorization_code or refresh_token")
	}
}

func (s *Server) invalidGrant(w http.ResponseWriter, ip string, now time.Time, description string) {
	s.tokenLimiter.Fail(ip, now)
	oauthError(w, http.StatusBadRequest, "invalid_grant", description)
}

func issueTokens(w http.ResponseWriter, access, refresh string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"access_token": access, "token_type": "Bearer",
		"expires_in": int(mcpAccessTTL.Seconds()), "refresh_token": refresh, "scope": "mcp"})
}

func (s *Server) exchangeMCPCode(w http.ResponseWriter, r *http.Request, now time.Time, ip string) {
	form := r.PostForm.Get
	code, err := s.store.TakeMCPCode(r.Context(), auth.HashToken(form("code")), now)
	if errors.Is(err, store.ErrNotFound) {
		s.invalidGrant(w, ip, now, "the code is unknown, used or expired")
		return
	} else if err != nil {
		s.internalError(w, "take MCP code", err)
		return
	}
	verifier := form("code_verifier")
	sum := sha256.Sum256([]byte(verifier))
	if len(verifier) < 43 || len(verifier) > 128 || form("client_id") != code.ClientID || form("redirect_uri") != code.RedirectURI ||
		subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(code.Challenge)) != 1 {
		s.invalidGrant(w, ip, now, "the code was issued for another request")
		return
	}
	if _, err := s.userFor(r.Context(), code.UserID); err != nil {
		s.invalidGrant(w, ip, now, "the account cannot be used")
		return
	}
	access, refresh := auth.NewToken(mcpAccessPref), auth.NewToken("syn_mcpr_")
	if err := s.store.CreateMCPConnection(r.Context(), store.MCPConnection{
		MCPConsent: code.MCPConsent, ID: auth.NewID("mcp_"),
		AccessHash: auth.HashToken(access), AccessExpires: now.Add(mcpAccessTTL), RefreshHash: auth.HashToken(refresh),
		CreatedAt: now, LastUsedAt: now, LastIP: ip,
	}); err != nil {
		s.internalError(w, "create MCP connection", err)
		return
	}
	issueTokens(w, access, refresh)
}

func (s *Server) refreshMCPToken(w http.ResponseWriter, r *http.Request, now time.Time, ip string) {
	old := auth.HashToken(r.PostForm.Get("refresh_token"))
	c, reused, err := s.store.MCPConnectionByRefresh(r.Context(), old, now)
	if errors.Is(err, store.ErrNotFound) {
		s.invalidGrant(w, ip, now, "the refresh token is unknown or expired")
		return
	} else if err != nil {
		s.internalError(w, "find MCP connection", err)
		return
	}
	if reused {
		if err := s.store.DeleteMCPConnection(r.Context(), c.ID); err != nil {
			s.internalError(w, "delete MCP connection", err)
			return
		}
		s.audit(r, c.UserID, "mcp:RevokeConnection", "srn:syncloud:mcp/"+c.ID,
			map[string]any{"client": c.ClientName, "reason": "a replaced refresh token was used again"})
		s.invalidGrant(w, ip, now, "the refresh token was already used; connect again")
		return
	}
	if r.PostForm.Get("client_id") != c.ClientID {
		s.invalidGrant(w, ip, now, "the refresh token belongs to another client")
		return
	}
	if _, err := s.userFor(r.Context(), c.UserID); err != nil {
		s.invalidGrant(w, ip, now, "the account cannot be used")
		return
	}
	access, refresh := auth.NewToken(mcpAccessPref), auth.NewToken("syn_mcpr_")
	ok, err := s.store.RotateMCPTokens(r.Context(), c.ID, old, auth.HashToken(access), auth.HashToken(refresh), now.Add(mcpAccessTTL), now, ip)
	if err != nil {
		s.internalError(w, "rotate MCP tokens", err)
		return
	}
	if !ok {
		s.invalidGrant(w, ip, now, "the refresh token was already used")
		return
	}
	issueTokens(w, access, refresh)
}
