// What a standby serves on its own loopback (Phase 30g): its registry and
// load balancer reach the leader through it, and images can still be pulled
// while no leader answers.

package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/api"
	"github.com/ridoysheikh/syncloud/internal/ha"
	"github.com/ridoysheikh/syncloud/internal/registry"
	"github.com/ridoysheikh/syncloud/internal/replica"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/system"
)

const registryTokenPath = "/api/v1/registry/token"

// standbyAPI passes token requests and registry notifications to the leader
// (leader is its private address, "" when none is known). When it does not
// answer, local gives out pull tokens; a notification is kept by the
// registry and sent again.
func standbyAPI(leader func() string, local http.Handler, log *slog.Logger) http.Handler {
	transport := &http.Transport{DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		ResponseHeaderTimeout: 5 * time.Second, IdleConnTimeout: 30 * time.Second}
	pass := func(w http.ResponseWriter, r *http.Request, otherwise http.HandlerFunc) {
		address := leader()
		if address == "" {
			otherwise(w, r)
			return
		}
		proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: address})
		proxy.Transport = transport
		proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
			log.Debug("standby controller: the leader does not answer", "path", r.URL.Path, "err", err)
			otherwise(w, r)
		}
		proxy.ServeHTTP(w, r)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+registryTokenPath, func(w http.ResponseWriter, r *http.Request) { pass(w, r, local.ServeHTTP) })
	mux.HandleFunc("POST "+system.RegistryEventsPath, func(w http.ResponseWriter, r *http.Request) {
		pass(w, r, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "no leader", http.StatusServiceUnavailable)
		})
	})
	return mux
}

// copyTokens gives out pull tokens from a copy of this standby's copy of the
// database, made again when the copy moved on.
type copyTokens struct {
	h *standbys

	mu   sync.Mutex
	at   replica.Position
	st   *store.Store
	next http.Handler
}

func (c *copyTokens) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(r.Context()); err != nil {
		c.h.log.Warn("standby controller: cannot give out pull tokens", "err", err)
		http.Error(w, "no leader, and this standby's copy cannot answer", http.StatusServiceUnavailable)
		return
	}
	c.next.ServeHTTP(w, r)
}

func (c *copyTokens) dir() string { return filepath.Join(c.h.cfg.DataDir, "ha", "read") }

func (c *copyTokens) load(ctx context.Context) error {
	at, _ := c.h.follower.Position()
	if c.st != nil && at == c.at {
		return nil
	}
	if c.h.tooOld() {
		return errors.New("the data was written by a newer release")
	}
	// Loading must not create keys: without the leader's they are useless.
	issuerDir := filepath.Join(c.h.cfg.DataDir, "registry")
	if _, err := os.Stat(filepath.Join(issuerDir, registry.CertFile)); err != nil {
		return err
	}
	issuer, err := registry.LoadOrCreateIssuer(issuerDir)
	if err != nil {
		return err
	}
	box, err := secrets.Load(c.h.cfg.DataDir)
	if err != nil {
		return err
	}
	c.close()
	if err := os.MkdirAll(c.dir(), 0o700); err != nil {
		return err
	}
	if err := c.h.follower.CopyDB(c.dir()); err != nil {
		return err
	}
	st, err := store.Open(context.WithoutCancel(ctx), filepath.Join(c.dir(), filepath.Base(c.h.follower.DB())))
	if err != nil {
		return err
	}
	c.st, c.at, c.next = st, at, api.PullTokens(st, box, issuer, c.h.log)
	return nil
}

func (c *copyTokens) close() {
	if c.st != nil {
		_ = c.st.Close()
		c.st = nil
	}
	_ = os.RemoveAll(c.dir())
}

// leaderAPI is the leader's private address for its API.
func (h *standbys) leaderAPI() string {
	c, err := ha.ReadCluster(h.cfg.DataDir)
	if err != nil || c == nil {
		return ""
	}
	_, port, err := net.SplitHostPort(h.cfg.Listen)
	if err != nil {
		return ""
	}
	id, _, elected := h.node.Leader()
	for _, v := range c.Voters {
		if v.ID == h.local.Self || elected && v.ID != id || !elected && v.Name != c.Leader {
			continue
		}
		if ap, err := netip.ParseAddrPort(v.Addr); err == nil {
			return net.JoinHostPort(ap.Addr().String(), port)
		}
	}
	return ""
}

// serveStandby listens where the leader's API would on loopback, until the
// returned function is called: before this controller leads.
func (h *standbys) serveStandby() (stop func()) {
	ln, err := net.Listen("tcp", loopbackURLHost(h.cfg.Listen))
	if err != nil {
		h.log.Warn("standby controller: cannot serve its registry", "err", err)
		return func() {}
	}
	tokens := &copyTokens{h: h}
	srv := &http.Server{Handler: standbyAPI(h.leaderAPI, tokens, h.log), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		tokens.mu.Lock()
		defer tokens.mu.Unlock()
		tokens.close()
	}
}
