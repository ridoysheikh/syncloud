package main

import (
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

// byHost serves the private listener: a request for one of hosts (name →
// local server URL) is passed to that server, everything else to next. A
// standby controller's load balancer reaches the registry and Git this way;
// both check who is asking themselves.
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
