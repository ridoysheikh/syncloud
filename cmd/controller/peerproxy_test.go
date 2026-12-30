package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A standby's load balancer sends the registry and Git to the leader's
// private listener, which hands each to the right local server.
func TestPrivateListenerPassesRegistryAndGit(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "registry "+r.Host+r.URL.Path)
	}))
	defer backend.Close()
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "api") })
	h := byHost(api, func() map[string]string {
		return map[string]string{"registry.example.com": backend.URL, "": backend.URL}
	})
	for host, want := range map[string]string{
		"registry.example.com":     "registry registry.example.com/v2/",
		"REGISTRY.example.com:443": "registry REGISTRY.example.com:443/v2/",
		"example.com":              "api",
		"":                         "api",
	} {
		r := httptest.NewRequest("GET", "/v2/", nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Body.String() != want {
			t.Errorf("Host %q: %q, want %q", host, w.Body.String(), want)
		}
	}
}
