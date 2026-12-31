package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/jobs"
	"github.com/ridoysheikh/syncloud/internal/mcp"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

const redirect = "http://127.0.0.1:7777/callback"

func withWorkloads(o *Options) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := nodes.NewRegistry(o.Store, o.Bus, log)
	gw := agentgw.New(o.Store, reg, log)
	o.Workloads = workload.NewManager(o.Store, gw, reg, nil, o.Bus, log)
	o.Jobs = jobs.NewManager(o.Store, gw, o.Workloads, reg, o.Bus, log)
	o.SecurityGroups = true
}

func pkce(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (e *testEnv) form(t *testing.T, path string, v url.Values) (int, map[string]any) {
	t.Helper()
	resp, err := http.PostForm(e.srv.URL+path, v)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

type agent struct {
	clientID, access, refresh string
}

func (e *testEnv) registerClient(t *testing.T) string {
	t.Helper()
	resp, body := e.do(t, "POST", "/oauth/register", map[string]any{"client_name": "Test agent", "redirect_uris": []string{redirect}}, nil)
	if resp.StatusCode != 201 {
		t.Fatalf("register: %d %v", resp.StatusCode, body)
	}
	return body["client_id"].(string)
}

// consent approves a client as the signed-in person and returns the code.
func (e *testEnv) consent(t *testing.T, clientID, verifier string, projects []string, logs bool) string {
	t.Helper()
	resp, body := e.do(t, "POST", "/api/v1/mcp/authorize", map[string]any{
		"clientId": clientID, "redirectUri": redirect, "responseType": "code",
		"codeChallenge": pkce(verifier), "codeChallengeMethod": "S256", "state": "st1", "projects": projects, "logs": logs,
	}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("authorize: %d %v", resp.StatusCode, body)
	}
	u, err := url.Parse(body["redirectUrl"].(string))
	if err != nil || u.Query().Get("state") != "st1" || u.Query().Get("iss") != e.srv.URL {
		t.Fatalf("redirect: %v %v", u, err)
	}
	return u.Query().Get("code")
}

func (e *testEnv) exchange(t *testing.T, clientID, code, verifier string) (int, map[string]any) {
	t.Helper()
	return e.form(t, "/oauth/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code},
		"redirect_uri": {redirect}, "code_verifier": {verifier}, "resource": {e.srv.URL + "/mcp"}})
}

func (e *testEnv) connectAgent(t *testing.T, projects []string, logs bool) agent {
	t.Helper()
	id := e.registerClient(t)
	verifier := strings.Repeat("v", 43)
	status, tok := e.exchange(t, id, e.consent(t, id, verifier, projects, logs), verifier)
	if status != 200 {
		t.Fatalf("token: %d %v", status, tok)
	}
	return agent{id, tok["access_token"].(string), tok["refresh_token"].(string)}
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func (e *testEnv) session(t *testing.T, a agent) *sdk.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	c := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	s, err := c.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: e.srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{a.access}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func call(t *testing.T, s *sdk.ClientSession, tool string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &sdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if x, ok := c.(*sdk.TextContent); ok {
			b.WriteString(x.Text)
		}
	}
	return b.String(), res.IsError
}

// pending is the change a tool asked for.
func pending(t *testing.T, s *sdk.ClientSession, tool string, args map[string]any) string {
	t.Helper()
	text, isErr := call(t, s, tool, args)
	var out struct{ ID, Status, ApprovalUrl string }
	if err := json.Unmarshal([]byte(text), &out); err != nil || isErr || out.Status != "pending" || !strings.HasSuffix(out.ApprovalUrl, "/approve/"+out.ID) {
		t.Fatalf("%s: want a pending change, got %s", tool, text)
	}
	return out.ID
}

func (e *testEnv) approve(t *testing.T, id string, minutes int) map[string]any {
	t.Helper()
	resp, body := e.do(t, "POST", "/api/v1/mcp/requests/"+id+"/approve", map[string]any{"rememberMinutes": minutes}, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("approve: %d %v", resp.StatusCode, body)
	}
	return body
}

func TestMCPDiscovery(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		if _, body := e.do(t, "GET", path, nil, nil); body["resource"] != e.srv.URL+"/mcp" {
			t.Fatalf("%s: %v", path, body)
		}
	}
	_, as := e.do(t, "GET", "/.well-known/oauth-authorization-server", nil, nil)
	if as["issuer"] != e.srv.URL || as["authorization_endpoint"] != e.srv.URL+"/connect" || as["registration_endpoint"] == nil {
		t.Fatalf("server metadata: %v", as)
	}
	// A browser session does not open the MCP endpoint.
	e.setupRoot(t)
	resp, _ := e.do(t, "POST", "/mcp", map[string]any{}, nil)
	if resp.StatusCode != 401 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource") {
		t.Fatalf("no token: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
}

func TestMCPTokens(t *testing.T) {
	e := newEnv(t)
	e.setupRoot(t)
	id := e.registerClient(t)
	verifier := strings.Repeat("v", 43)

	if status, body := e.exchange(t, id, e.consent(t, id, verifier, nil, true), strings.Repeat("w", 43)); status != 400 || body["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %v", status, body)
	}
	code := e.consent(t, id, verifier, nil, true)
	status, first := e.exchange(t, id, code, verifier)
	if status != 200 || first["expires_in"] != float64(600) {
		t.Fatalf("token: %d %v", status, first)
	}
	if status, _ := e.exchange(t, id, code, verifier); status != 400 {
		t.Fatalf("code used twice: %d", status)
	}
	// The MCP token is for /mcp only.
	access := first["access_token"].(string)
	if resp, _ := e.as(t).do(t, "GET", "/api/v1/auth/me", nil, map[string]string{"Authorization": "Bearer " + access}); resp.StatusCode != 401 {
		t.Fatalf("MCP token on the API: %d", resp.StatusCode)
	}

	refresh := func(token string) (int, map[string]any) {
		return e.form(t, "/oauth/token", url.Values{"grant_type": {"refresh_token"}, "client_id": {id}, "refresh_token": {token}})
	}
	status, second := refresh(first["refresh_token"].(string))
	if status != 200 || second["access_token"] == access {
		t.Fatalf("refresh: %d %v", status, second)
	}
	e.session(t, agent{access: second["access_token"].(string)})
	// An old refresh token means a copy exists: the connection ends.
	if status, _ := refresh(first["refresh_token"].(string)); status != 400 {
		t.Fatalf("reused refresh token: %d", status)
	}
	if status, _ := refresh(second["refresh_token"].(string)); status != 400 {
		t.Fatalf("connection outlived a reused token: %d", status)
	}

	a := e.connectAgent(t, nil, true)
	_, list := e.do(t, "GET", "/api/v1/mcp/connections", nil, nil)
	items := list["items"].([]any)
	conn := items[0].(map[string]any)["id"].(string)
	if resp, _ := e.do(t, "DELETE", "/api/v1/mcp/connections/"+conn, nil, nil); resp.StatusCode != 204 {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", "/mcp", map[string]any{}, map[string]string{"Authorization": "Bearer " + a.access}); resp.StatusCode != 401 {
		t.Fatalf("revoked token: %d", resp.StatusCode)
	}

	// A new password disconnects agents.
	a = e.connectAgent(t, nil, true)
	if resp, body := e.do(t, "POST", "/api/v1/iam/password", map[string]any{"current": pw, "new": "another-long-password"}, nil); resp.StatusCode != 204 {
		t.Fatalf("password: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "POST", "/mcp", map[string]any{}, map[string]string{"Authorization": "Bearer " + a.access}); resp.StatusCode != 401 {
		t.Fatalf("token after a password change: %d", resp.StatusCode)
	}
}

func TestMCPReadAndChange(t *testing.T) {
	e := newEnv(t, withWorkloads)
	e.setupRoot(t)
	s := e.session(t, e.connectAgent(t, nil, false))

	if text, _ := call(t, s, "whoami", nil); !strings.Contains(text, "root@example.com") {
		t.Fatalf("whoami: %s", text)
	}
	// Nothing changes before the person approves.
	id := pending(t, s, "change_operation", map[string]any{"operation": "createProject", "body": map[string]any{"name": "shop"}})
	if text, _ := call(t, s, "read_operation", map[string]any{"operation": "listProjects"}); strings.Contains(text, "shop") {
		t.Fatalf("project before approval: %s", text)
	}
	_, req := e.do(t, "GET", "/api/v1/mcp/requests/"+id, nil, nil)
	if req["operation"] != "createProject" || req["status"] != "pending" || req["client"] != "Test agent" {
		t.Fatalf("request page: %v", req)
	}
	if got := e.approve(t, id, 0); got["status"] != "done" || got["httpStatus"] != float64(201) {
		t.Fatalf("approved: %v", got)
	}
	if text, isErr := call(t, s, "get_change", map[string]any{"id": id}); isErr || !strings.Contains(text, `"status":"done"`) {
		t.Fatalf("get_change: %s", text)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/mcp/requests/"+id+"/approve", map[string]any{}, nil); resp.StatusCode != 409 {
		t.Fatalf("approved twice: %d", resp.StatusCode)
	}

	// Variable values never come back, and a patch keeps the ones not named.
	deploy := map[string]any{"project": "shop", "env": "production", "service": "web",
		"spec": map[string]any{"image": "nginx:1.27", "env": map[string]any{"API_KEY": "hunter2-very-secret", "MODE": "a"}, "desiredCount": 1}}
	id = pending(t, s, "deploy_service", deploy)
	e.approve(t, id, 0)
	id = pending(t, s, "deploy_service", map[string]any{"project": "shop", "env": "production", "service": "web",
		"spec": map[string]any{"image": "nginx:1.28", "env": map[string]any{"MODE": "b"}}})
	e.approve(t, id, 0)
	text, isErr := call(t, s, "get_service", map[string]any{"project": "shop", "env": "production", "service": "web"})
	if isErr || strings.Contains(text, "hunter2") || !strings.Contains(text, "API_KEY") || !strings.Contains(text, "nginx:1.28") {
		t.Fatalf("get_service: %s", text)
	}
	_, svc := e.do(t, "GET", "/api/v1/projects/shop/environments/production/services/web", nil, nil)
	spec := svc["spec"].(map[string]any)
	if env := spec["env"].(map[string]any); env["API_KEY"] != "hunter2-very-secret" || env["MODE"] != "b" || svc["desiredCount"] != float64(1) {
		t.Fatalf("after the patch: %v", svc)
	}

	// Refused whatever the person could approve.
	for _, op := range []string{"createToken", "getDatabaseCredentials"} {
		if text, isErr := call(t, s, "change_operation", map[string]any{"operation": op}); !isErr {
			t.Fatalf("%s: %s", op, text)
		}
	}
	if text, isErr := call(t, s, "query_logs", map[string]any{}); !isErr || !strings.Contains(text, "switched off") {
		t.Fatalf("logs off: %s", text)
	}

	// The window covers changes, never deletes.
	id = pending(t, s, "scale_service", map[string]any{"project": "shop", "env": "production", "service": "web", "desiredCount": 2})
	e.approve(t, id, 5)
	if text, isErr := call(t, s, "scale_service", map[string]any{"project": "shop", "env": "production", "service": "web", "desiredCount": 3}); isErr || !strings.Contains(text, `"status":"done"`) {
		t.Fatalf("in the window: %s", text)
	}
	id = pending(t, s, "change_operation", map[string]any{"operation": "deleteService", "params": map[string]any{"project": "shop", "env": "production", "service": "web"}})
	if resp, _ := e.do(t, "POST", "/api/v1/mcp/requests/"+id+"/deny", nil, nil); resp.StatusCode != 200 {
		t.Fatalf("deny: %d", resp.StatusCode)
	}
	if text, isErr := call(t, s, "get_change", map[string]any{"id": id}); !isErr || !strings.Contains(text, "denied") {
		t.Fatalf("denied change: %s", text)
	}

	var audited int
	if err := e.st.R.QueryRow(`SELECT count(*) FROM audit_events WHERE detail LIKE '%"via":"mcp"%' AND detail LIKE '%"approval":"req_%'`).Scan(&audited); err != nil || audited == 0 {
		t.Fatalf("audit of agent changes: %d %v", audited, err)
	}
}

func TestMCPProjectLimit(t *testing.T) {
	e := newEnv(t, withWorkloads)
	e.setupRoot(t)
	for _, name := range []string{"shop", "blog"} {
		if resp, body := e.do(t, "POST", "/api/v1/projects", map[string]any{"name": name}, nil); resp.StatusCode != 201 {
			t.Fatalf("project: %d %v", resp.StatusCode, body)
		}
	}
	s := e.session(t, e.connectAgent(t, []string{"shop"}, true))
	if text, isErr := call(t, s, "read_operation", map[string]any{"operation": "listProjects"}); isErr || !strings.Contains(text, "shop") || strings.Contains(text, "blog") {
		t.Fatalf("projects: %s", text)
	}
	for _, args := range []map[string]any{
		{"operation": "listEnvironments", "params": map[string]any{"project": "blog"}},
		{"operation": "listNodes"},
		{"operation": "listUsers"},
	} {
		if text, isErr := call(t, s, "read_operation", args); !isErr {
			t.Fatalf("%v outside the limit: %s", args["operation"], text)
		}
	}
	// Approving does not lift the limit.
	id := pending(t, s, "change_operation", map[string]any{"operation": "createProject", "body": map[string]any{"name": "other"}})
	if got := e.approve(t, id, 0); got["status"] != "failed" || got["httpStatus"] != float64(403) {
		t.Fatalf("outside the limit: %v", got)
	}
}

func TestMCPClientDocument(t *testing.T) {
	var docURL string
	docs := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := docURL
		if r.URL.Path != "/client.json" {
			id = docURL // served from another address than it names
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": id, "client_name": "Claude Code", "redirect_uris": []string{"http://localhost/callback"}})
	}))
	defer docs.Close()
	docURL = docs.URL + "/client.json"

	q := func(id, redirect string) string {
		return "/api/v1/mcp/authorize?" + url.Values{"client_id": {id}, "redirect_uri": {redirect}, "response_type": {"code"},
			"code_challenge": {pkce(strings.Repeat("v", 43))}, "code_challenge_method": {"S256"}}.Encode()
	}
	e := newEnv(t, func(o *Options) { o.MCPClientDocs = docs.Client() })
	e.setupRoot(t)
	// Any port on this machine; nowhere else.
	if resp, body := e.do(t, "GET", q(docURL, "http://localhost:53123/callback"), nil, nil); resp.StatusCode != 200 ||
		body["client"] != "Claude Code" || body["clientHost"] != strings.TrimPrefix(docs.URL, "https://") {
		t.Fatalf("document: %d %v", resp.StatusCode, body)
	}
	for name, path := range map[string]string{
		"redirect elsewhere": q(docURL, "https://evil.example/callback"),
		"another path":       q(docURL, "http://localhost:1/other"),
		"borrowed document":  q(docs.URL+"/other.json", "http://localhost:1/callback"),
	} {
		if resp, body := e.do(t, "GET", path, nil, nil); resp.StatusCode != 400 {
			t.Errorf("%s: %d %v", name, resp.StatusCode, body)
		}
	}

	// Without the test's client, this machine and private networks are not read.
	real := newEnv(t)
	real.setupRoot(t)
	if resp, body := real.do(t, "GET", q(docURL, "http://localhost:1/callback"), nil, nil); resp.StatusCode != 400 ||
		!strings.Contains(body["error"].(map[string]any)["message"].(string), "not a public address") {
		t.Fatalf("private address: %d %v", resp.StatusCode, body)
	}
}

func TestMCPRedirects(t *testing.T) {
	for uri, want := range map[string]bool{
		"https://claude.ai/api/mcp/auth_callback": true,
		"http://127.0.0.1:8080/cb":                true,
		"cursor://anysphere.cursor-mcp/oauth":     true,
		"http://example.com/cb":                   false,
		"javascript:alert(1)":                     false,
		"data:text/html,x":                        false,
		"https://a.example/cb#frag":               false,
		"/relative":                               false,
	} {
		if validRedirect(uri) != want {
			t.Errorf("validRedirect(%q) = %v", uri, !want)
		}
	}
}

// A client that can open a page is handed the approval page itself.
func TestMCPApprovalPageOpenedByClient(t *testing.T) {
	e := newEnv(t, withWorkloads)
	e.setupRoot(t)
	a := e.connectAgent(t, nil, true)
	var opened string
	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, &sdk.ClientOptions{
		Capabilities: &sdk.ClientCapabilities{Elicitation: &sdk.ElicitationCapabilities{URL: &sdk.URLElicitationCapabilities{}}},
		ElicitationHandler: func(_ context.Context, req *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
			opened = req.Params.URL
			e.approve(t, req.Params.ElicitationID, 0)
			return &sdk.ElicitResult{Action: "accept"}, nil
		},
	})
	s, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: e.srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{a.access}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	text, isErr := call(t, s, "change_operation", map[string]any{"operation": "createProject", "body": map[string]any{"name": "shop"}})
	if isErr || !strings.Contains(text, `"status":"done"`) || !strings.HasPrefix(opened, e.srv.URL+"/approve/req_") {
		t.Fatalf("opened %q, got %s", opened, text)
	}
}

// Nothing an agent can read without naming a project shows one outside its limit.
func TestMCPProjectLimitOnEveryListing(t *testing.T) {
	e := newEnv(t, withWorkloads)
	e.setupRoot(t)
	for _, name := range []string{"shop", "zzblog"} {
		if resp, body := e.do(t, "POST", "/api/v1/projects", map[string]any{"name": name}, nil); resp.StatusCode != 201 {
			t.Fatalf("project: %d %v", resp.StatusCode, body)
		}
		base := "/api/v1/projects/" + name + "/environments/production"
		if resp, body := e.do(t, "PUT", base+"/services/"+name+"-web", map[string]any{"image": "nginx:1.27", "desiredCount": 1}, nil); resp.StatusCode >= 300 {
			t.Fatalf("service: %d %v", resp.StatusCode, body)
		}
		job := map[string]any{"kind": "oneoff", "task": map[string]any{"image": "alpine:3"}, "command": []string{"true"}}
		if resp, body := e.do(t, "PUT", base+"/jobs/"+name+"-job", job, nil); resp.StatusCode >= 300 {
			t.Fatalf("job: %d %v", resp.StatusCode, body)
		}
	}
	all := e.session(t, e.connectAgent(t, nil, true))
	limited := e.session(t, e.connectAgent(t, []string{"shop"}, true))
	seen := 0
	for _, op := range mcp.NewCatalog(OpenAPISpec).All() {
		if mcp.ClassOf(op.ID) != mcp.Read || slices.ContainsFunc(op.Params, func(p mcp.Param) bool { return p.Required }) {
			continue
		}
		args := map[string]any{"operation": op.ID}
		if text, isErr := call(t, all, "read_operation", args); !isErr && strings.Contains(text, "zzblog") {
			seen++
		}
		if text, isErr := call(t, limited, "read_operation", args); !isErr && strings.Contains(text, "zzblog") {
			t.Errorf("%s shows another project: %.300s", op.ID, text)
		}
	}
	if seen < 3 {
		t.Fatalf("the other project should show up without a limit, saw it %d times", seen)
	}
	// A read that takes a body: allowed inside the limit, refused outside it.
	reach := func(s *sdk.ClientSession, project string) (string, bool) {
		return call(t, s, "read_operation", map[string]any{"operation": "checkReachability",
			"params": map[string]any{"from": "platform", "to": project + "/production/" + project + "-web", "port": 80}})
	}
	if text, isErr := reach(limited, "shop"); isErr || !strings.Contains(text, "verdict") {
		t.Errorf("reachability inside the limit: %s", text)
	}
	if text, isErr := reach(limited, "zzblog"); !isErr {
		t.Errorf("reachability outside the limit: %s", text)
	}
}

// A value planted wherever values are kept comes back from no read.
func TestMCPNoReadShowsAPlantedSecret(t *testing.T) {
	e := newEnv(t, withWorkloads)
	e.setupRoot(t)
	const planted = "Zq9-planted-value"
	base := "/api/v1/projects/shop/environments/production"
	must := func(method, path string, body any) {
		t.Helper()
		if resp, got := e.do(t, method, path, body, nil); resp.StatusCode >= 300 {
			t.Fatalf("%s %s: %d %v", method, path, resp.StatusCode, got)
		}
	}
	must("POST", "/api/v1/projects", map[string]any{"name": "shop"})
	must("PUT", base+"/variables", map[string]any{"variables": map[string]string{"SHARED": planted}})
	must("PUT", base+"/services/web", map[string]any{"image": "nginx:1.27", "desiredCount": 1, "env": map[string]string{"OWN": planted}})
	must("PUT", base+"/jobs/nightly", map[string]any{"kind": "oneoff", "task": map[string]any{"image": "alpine:3", "env": map[string]string{"IN": planted}},
		"command": []string{"true"}, "env": map[string]string{"OUT": planted}})

	s := e.session(t, e.connectAgent(t, nil, true))
	known := map[string]any{"project": "shop", "env": "production", "service": "web", "job": "nightly"}
	read := 0
	for _, op := range mcp.NewCatalog(OpenAPISpec).All() {
		if mcp.ClassOf(op.ID) != mcp.Read {
			continue
		}
		params, reachable := map[string]any{}, true
		for _, p := range op.Params {
			if v, ok := known[p.Name]; ok {
				params[p.Name] = v
			} else if p.Required {
				reachable = false
			}
		}
		if !reachable {
			continue
		}
		text, isErr := call(t, s, "read_operation", map[string]any{"operation": op.ID, "params": params})
		if strings.Contains(text, planted) {
			t.Errorf("%s shows the value: %.400s", op.ID, text)
		}
		if !isErr {
			read++
		}
	}
	if read < 20 {
		t.Fatalf("only %d reads answered", read)
	}
}
