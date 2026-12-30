package netcfg

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// patroni serves Patroni's GET /primary on its own loopback address and returns
// host:port. asked counts the requests.
func patroni(t *testing.T, host string, status int, asked *atomic.Int32) string {
	t.Helper()
	ln, err := net.Listen("tcp", host+":0")
	if err != nil {
		t.Skipf("no loopback alias %s: %v", host, err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked != nil {
			asked.Add(1)
		}
		switch r.URL.Path {
		case "/primary":
			w.WriteHeader(status)
		case "/replica": // 200 on a healthy replica
			if status == http.StatusOK {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().String()
}

// valkey answers AUTH and ROLE with role for the given password.
func valkey(t *testing.T, password, role string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				command := func() []string {
					head, err := r.ReadString('\n')
					if err != nil || !strings.HasPrefix(head, "*") {
						return nil
					}
					var args []string
					for range int(head[1] - '0') {
						_, _ = r.ReadString('\n') // $len
						a, err := r.ReadString('\n')
						if err != nil {
							return nil
						}
						args = append(args, strings.TrimRight(a, "\r\n"))
					}
					return args
				}
				for args := command(); args != nil; args = command() {
					switch {
					case args[0] == "AUTH" && args[2] == password:
						_, _ = c.Write([]byte("+OK\r\n"))
					case args[0] == "AUTH":
						_, _ = c.Write([]byte("-WRONGPASS invalid username-password pair\r\n"))
					case args[0] == "ROLE":
						_, _ = c.Write([]byte("*3\r\n$" + map[string]string{"master": "6", "slave": "5"}[role] + "\r\n" + role + "\r\n:0\r\n*0\r\n"))
					}
				}
			}()
		}
	}()
	return ln.Addr().String()
}

func check(kind string, members ...string) *agentv1.LeaderCheck {
	return &agentv1.LeaderCheck{Kind: kind, Members: members}
}

func TestLeaderOfPatroni(t *testing.T) {
	a, b, c := patroni(t, "127.0.0.2", 503, nil), patroni(t, "127.0.0.3", 200, nil), patroni(t, "127.0.0.4", 503, nil)
	got, ok := leaderOf(context.Background(), check("patroni", a, b, c))
	if !ok || got != b {
		t.Errorf("leader %q %v, want %q", got, ok, b)
	}
}

// Two members claiming to be primary means the node cannot know: leave it.
func TestLeaderOfTwoPrimaries(t *testing.T) {
	a, b := patroni(t, "127.0.0.2", 200, nil), patroni(t, "127.0.0.3", 200, nil)
	if got, ok := leaderOf(context.Background(), check("patroni", a, b)); ok {
		t.Errorf("chose %q", got)
	}
}

func TestLeaderOfNobody(t *testing.T) {
	a := patroni(t, "127.0.0.2", 503, nil)
	if got, ok := leaderOf(context.Background(), check("patroni", a, "127.0.0.3:1")); ok {
		t.Errorf("chose %q", got)
	}
}

func TestLeaderOfValkey(t *testing.T) {
	m, s := valkey(t, "pw", "master"), valkey(t, "pw", "slave")
	c := check("valkey", s, m)
	c.Username, c.Password = "syncloud-role", "pw"
	if got, ok := leaderOf(context.Background(), c); !ok || got != m {
		t.Errorf("leader %q %v, want %q", got, ok, m)
	}
	c.Password = "wrong"
	if got, ok := leaderOf(context.Background(), c); ok {
		t.Errorf("chose %q without a valid password", got)
	}
}

// database builds the discovery of a database with the members' check addresses.
func database(members ...string) *agentv1.Discovery {
	lc := check("patroni", members...)
	first, _, _ := net.SplitHostPort(members[0])
	backend := []string{first + ":5432"}
	return &agentv1.Discovery{Services: []*agentv1.VirtualService{
		{Id: "dbw1", Vip: "10.92.0.1", Ports: []*agentv1.VirtualPort{{Protocol: "tcp", Port: 5432, Backends: backend, Leader: lc}}},
		{Id: "dbr1", Vip: "10.92.0.2", Ports: []*agentv1.VirtualPort{{Protocol: "tcp", Port: 5432, Backends: backend, Leader: lc, Replicas: true}}},
	}}
}

func backends(m *Manager, i int) []string { return m.services()[i].Ports[0].Backends }

func away(t *testing.T, d *agentv1.Discovery) *Manager {
	t.Helper()
	m, err := New(t.TempDir(), nil, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	m.SubmitDiscovery(d)
	m.SetConnected(true)
	m.SetConnected(false)
	m.disconnectedAt = time.Now().Add(-leaderGrace - time.Second)
	return m
}

func TestConnectedAgentLeavesTheAddress(t *testing.T) {
	var asked atomic.Int32
	old, new := patroni(t, "127.0.0.2", 503, &asked), patroni(t, "127.0.0.3", 200, &asked)
	m := away(t, database(old, new))
	m.SetConnected(true)
	m.checkLeaders(context.Background())
	m.SetConnected(false) // and just after losing it, the controller may be back at once
	m.checkLeaders(context.Background())
	if asked.Load() != 0 || !slices.Equal(backends(m, 0), []string{"127.0.0.2:5432"}) {
		t.Errorf("asked %d times; backends %v", asked.Load(), backends(m, 0))
	}
	m.disconnectedAt = time.Now().Add(-leaderGrace - time.Second)
	m.checkLeaders(context.Background())
	if !slices.Equal(backends(m, 0), []string{"127.0.0.3:5432"}) {
		t.Errorf("after %s away: %v", leaderGrace, backends(m, 0))
	}
}

func TestReadAddressExcludesThePrimary(t *testing.T) {
	primary := patroni(t, "127.0.0.2", 200, nil)
	replica := patroni(t, "127.0.0.3", 503, nil)
	d := database(replica, primary, "127.0.0.4:1") // the third does not answer
	m := away(t, d)
	m.checkLeaders(context.Background())
	if !slices.Equal(backends(m, 0), []string{"127.0.0.2:5432"}) || !slices.Equal(backends(m, 1), []string{"127.0.0.3:5432"}) {
		t.Errorf("read-write %v, read-only %v", backends(m, 0), backends(m, 1))
	}
	// The controller's word replaces what the node worked out.
	if d.Services[0].Ports[0].Backends[0] != "127.0.0.3:5432" {
		t.Errorf("the received directory was changed: %v", d.Services[0].Ports[0].Backends)
	}
	m.SubmitDiscovery(d)
	if !slices.Equal(backends(m, 0), []string{"127.0.0.3:5432"}) {
		t.Errorf("after a new directory: %v", backends(m, 0))
	}
}
