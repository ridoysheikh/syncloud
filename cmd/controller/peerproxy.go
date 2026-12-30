package main

import (
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

// byHost passes a request for one of hosts to that local server, so a standby's
// load balancer can reach the registry and Git. Both authenticate on their own.
func byHost(next http.Handler, hosts func() map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.Host
		if h, _, err := net.SplitHostPort(name); err == nil {
			name = h
		}
		if target, ok := hosts()[strings.ToLower(name)]; ok && name != "" {
			if u, err := url.Parse(target); err == nil {
				httputil.NewSingleHostReverseProxy(u).ServeHTTP(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
