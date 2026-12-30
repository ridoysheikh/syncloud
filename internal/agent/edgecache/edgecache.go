// Package edgecache is the address a node's Traefik reads its routes from
// (Phase 30a): the agent asks the controller and keeps the last answer, so a
// Traefik that restarts while the controller is away still has its routes and
// certificates. While the controller is away, servers the node cannot connect
// to are left out of that copy.
package edgecache

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const (
	// Addr is Traefik's endpoint on the node.
	Addr = "127.0.0.1:7071"
	// Feature is in Hello.features of agents that serve Addr.
	Feature = "edge-cache"
	// TaskID is the edge Traefik's task, which reads from Addr.
	TaskID = "sys-edge-traefik"
	// TokenHeader carries Traefik's token to the controller.
	TokenHeader = "X-Syncloud-Token"
	// NarrowedHeader is on answers that hold only the nearest servers: the
	// copy to keep is then the one asked with full=1.
	NarrowedHeader = "X-Syncloud-Narrowed"
	// fullEvery is how often the full copy is fetched again.
	fullEvery = 10 * time.Second

	// Traefik asks every 2 s: a controller slower than this is treated as away.
	upstreamTimeout = 1500 * time.Millisecond
	// probeTimeout bounds one try to connect to a server of a saved copy. With
	// upstreamTimeout it stays under the 5 s Traefik waits for an answer.
	probeTimeout = 1500 * time.Millisecond
	// deadAfter tries in a row must fail before a server is left out.
	deadAfter = 2
	maxBody   = 64 << 20
	dirName   = "edge-cache"
)

// Cache serves the controller's Traefik configuration, or its last copy.
type Cache struct {
	Dir      string        // the agent's data directory
	Upstream func() string // the controller's URL on the private network

	mu     sync.Mutex
	fullAt map[string]time.Time // query -> when the full copy was fetched
	fails  map[string]int       // server address -> failed tries in a row
}

var client = &http.Client{Timeout: upstreamTimeout}

// ServeHTTP passes the request to the controller. With the controller away or
// broken it answers with the saved copy, to the same token only.
func (c *Cache) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := sha256.Sum256([]byte(r.Header.Get(TokenHeader)))
	code, body, narrowed := c.fetch(r, r.URL.RequestURI())
	switch {
	case code == http.StatusOK:
		if narrowed {
			c.keepFull(r, token[:])
		} else {
			c.save(r.URL.RawQuery, token[:], body)
		}
		reply(w, body)
	case code != 0 && code < 500: // a refusal is the controller's answer
		http.Error(w, http.StatusText(code), code)
	default:
		saved, err := os.ReadFile(c.path(r.URL.RawQuery))
		if err != nil || len(saved) < sha256.Size {
			http.Error(w, "the controller is not reachable and there is no saved copy", http.StatusBadGateway)
			return
		}
		if subtle.ConstantTimeCompare(saved[:sha256.Size], token[:]) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		reply(w, c.withoutDead(saved[sha256.Size:]))
	}
}

// withoutDead leaves out of a saved copy the servers this node cannot connect
// to. The copy lists every server, and with the controller away nothing else
// takes a dead one out: Traefik counts a failure only when a request waits for
// it, and needs many of them. A service with no server left keeps its list.
func (c *Cache) withoutDead(body []byte) []byte {
	var cfg map[string]any
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if d.Decode(&cfg) != nil {
		return body
	}
	type balancer struct {
		lb      map[string]any
		servers []any
	}
	var balancers []balancer
	addrs := map[string]bool{}
	for _, proto := range []string{"http", "tcp"} { // udp has nothing to connect to
		section, _ := cfg[proto].(map[string]any)
		services, _ := section["services"].(map[string]any)
		for _, service := range services {
			m, _ := service.(map[string]any)
			lb, _ := m["loadBalancer"].(map[string]any)
			servers, _ := lb["servers"].([]any)
			if len(servers) < 2 {
				continue
			}
			balancers = append(balancers, balancer{lb, servers})
			for _, server := range servers {
				if a := dialAddr(server); a != "" {
					addrs[a] = true
				}
			}
		}
	}
	dead := c.dead(addrs)
	changed := false
	for _, b := range balancers {
		kept := slices.DeleteFunc(slices.Clone(b.servers), func(server any) bool { return dead[dialAddr(server)] })
		if len(kept) == 0 || len(kept) == len(b.servers) {
			continue
		}
		b.lb["servers"], changed = kept, true
	}
	if !changed {
		return body
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		return body
	}
	return out
}

// dialAddr is the "host:port" of a server entry ("" when it has none).
func dialAddr(server any) string {
	s, _ := server.(map[string]any)
	if a, ok := s["address"].(string); ok {
		return a
	}
	raw, _ := s["url"].(string)
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// dead tries every address at once and returns those that have now failed
// deadAfter times in a row.
func (c *Cache) dead(addrs map[string]bool) map[string]bool {
	var wg sync.WaitGroup
	var mu sync.Mutex
	failed := map[string]bool{}
	for a := range addrs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Not the request's context: a caller that leaves is no sign of
			// a dead server.
			conn, err := net.DialTimeout("tcp", a, probeTimeout)
			if err == nil {
				conn.Close()
			}
			mu.Lock()
			failed[a] = err != nil
			mu.Unlock()
		}()
	}
	wg.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fails == nil {
		c.fails = map[string]int{}
	}
	out := map[string]bool{}
	for a, bad := range failed {
		if !bad {
			delete(c.fails, a)
			continue
		}
		c.fails[a]++
		if c.fails[a] >= deadAfter {
			out[a] = true
		}
	}
	return out
}

// keepFull saves the answer with every server, now and then.
func (c *Cache) keepFull(r *http.Request, token []byte) {
	query := r.URL.RawQuery
	c.mu.Lock()
	due := time.Since(c.fullAt[query]) >= fullEvery
	if due {
		if c.fullAt == nil {
			c.fullAt = map[string]time.Time{}
		}
		c.fullAt[query] = time.Now()
	}
	c.mu.Unlock()
	if !due {
		return
	}
	uri := r.URL.Path + "?full=1"
	if query != "" {
		uri += "&" + query
	}
	if code, body, _ := c.fetch(r, uri); code == http.StatusOK {
		c.save(query, token, body)
	} else {
		c.mu.Lock()
		delete(c.fullAt, query) // try again on the next poll
		c.mu.Unlock()
	}
}

// fetch asks the controller; code 0 means no answer.
func (c *Cache) fetch(r *http.Request, uri string) (code int, body []byte, narrowed bool) {
	up := c.Upstream()
	if up == "" {
		return 0, nil, false
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, up+uri, nil)
	if err != nil {
		return 0, nil, false
	}
	req.Header.Set(TokenHeader, r.Header.Get(TokenHeader))
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, false
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, nil, false
	}
	return resp.StatusCode, body, resp.Header.Get(NarrowedHeader) != ""
}

func reply(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func (c *Cache) path(query string) string {
	sum := sha256.Sum256([]byte(query))
	return filepath.Join(c.Dir, dirName, hex.EncodeToString(sum[:8]))
}

// save keeps the copy, 0600 as it holds the certificates' keys. Traefik polls
// every 2 s, so an unchanged answer is not written again.
func (c *Cache) save(query string, token, body []byte) {
	path := c.path(query)
	file := append(append([]byte{}, token...), body...)
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, file) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*") // 0600
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(file)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		_ = os.Rename(tmp.Name(), path)
	}
}

// Clear removes the copies: the node is no longer a load balancer.
func (c *Cache) Clear() error {
	return os.RemoveAll(filepath.Join(c.Dir, dirName))
}
