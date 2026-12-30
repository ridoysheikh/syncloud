package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/system"
)

// A standby's registry and load balancer ask it for two things. Both go to
// the leader; while none answers, only a pull token is given out.
func TestStandbyAPI(t *testing.T) {
	leader := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pass, _ := r.BasicAuth()
		if pass == "wrong" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, "leader "+r.Method+" "+r.URL.Path+" "+r.Header.Get(system.TraefikTokenHeader)+pass)
	}))
	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "local") })
	address := strings.TrimPrefix(leader.URL, "http://")
	api := httptest.NewServer(standbyAPI(func() string { return address }, local,
		slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer api.Close()
	ask := func(method, path, pass string) (int, string) {
		req, _ := http.NewRequest(method, api.URL+path, strings.NewReader("{}"))
		req.SetBasicAuth("u", pass)
		req.Header.Set(system.TraefikTokenHeader, "t:")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
	const token, events = "/api/v1/registry/token", system.RegistryEventsPath
	check := func(method, path, pass string, code int, body string) {
		t.Helper()
		if c, b := ask(method, path, pass); c != code || body != "" && b != body {
			t.Errorf("%s %s: %d %q, want %d %q", method, path, c, b, code, body)
		}
	}
	check("GET", token, "p", 200, "leader GET "+token+" t:p")
	check("POST", events, "p", 200, "leader POST "+events+" t:p")
	check("GET", token, "wrong", 401, "") // the leader's refusal stands
	check("GET", "/api/v1/nodes", "p", 404, "")

	leader.Close()
	check("GET", token, "p", 200, "local")
	// The registry keeps its notification and sends it again.
	check("POST", events, "p", 503, "")
	address = "" // no leader known
	check("GET", token, "p", 200, "local")
}
