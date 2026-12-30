package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// server is one control server's address: it passes connections to a gateway
// until it dies. With no target it takes connections and never answers, like
// a server that lost power behind a router that still knows it.
type server struct {
	ln    net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func startServer(t *testing.T, target string) *server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{ln: ln}
	t.Cleanup(s.die)
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			s.keep(in)
			if target == "" {
				continue
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				in.Close()
				continue
			}
			s.keep(out)
			go func() { _, _ = io.Copy(out, in); out.Close() }()
			go func() { _, _ = io.Copy(in, out); in.Close() }()
		}
	}()
	return s
}

func (s *server) keep(c net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns = append(s.conns, c)
}

func (s *server) die() {
	s.ln.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		c.Close()
	}
}

func (s *server) addr() string { return s.ln.Addr().String() }

// gateway starts a second control server's gateway on the same cluster.
func (c *cluster) secondGateway(t *testing.T) (*agentgw.Gateway, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gw := agentgw.New(c.st, c.registry, slog.New(slog.NewTextHandler(io.Discard, nil)))
	go gw.ServeListener(ctx, c.ca, []string{"127.0.0.1"}, ln)
	return gw, ln.Addr().String()
}

func setControlServers(t *testing.T, dir string, addrs ...string) {
	t.Helper()
	path := filepath.Join(dir, stateFile)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	st.Gateway, st.Gateways = "", nil
	for _, a := range addrs {
		st.Gateways = append(st.Gateways, Endpoint{Address: a})
	}
	out, _ := json.Marshal(st)
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}

// Three addresses, two of them dead: the agent is with the new leader within
// five seconds of the old one dying.
func TestAgentFindsTheLeaderWithinFiveSeconds(t *testing.T) {
	c := startCluster(t)
	var leads atomic.Int32 // 1: the first gateway, 2: the second
	leads.Store(1)
	c.gateway.SetLeadership(func() (uint64, bool) { return 1, leads.Load() == 1 })
	other, otherAddr := c.secondGateway(t)
	other.SetLeadership(func() (uint64, bool) { return 2, leads.Load() == 2 })

	ctx := context.Background()
	dir := t.TempDir()
	st, err := Join(ctx, dir, c.apiURL, c.joinToken(t, true), "w-01", "")
	if err != nil {
		t.Fatal(err)
	}
	state, _, _, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := startServer(t, state.endpoints()[0].Address)
	silent := startServer(t, "")
	next := startServer(t, otherAddr)
	setControlServers(t, dir, old.addr(), silent.addr(), next.addr())

	engine := fakeEngine(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("[]")) })
	said := &agentLog{}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = RunWith(runCtx, dir, engine, slog.New(slog.NewTextHandler(said, nil)), Options{})
	}()
	defer func() { cancel(); <-done }()
	waitFor(t, "the agent to connect to the first leader", func() bool {
		v, ok := c.registry.Get(st.NodeID)
		return ok && v.Status == store.NodeReady && said.accepted() == 1
	})

	leads.Store(2)
	old.die()
	deadline := time.Now().Add(5 * time.Second)
	for said.accepted() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("the agent did not reach the new leader within five seconds")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
