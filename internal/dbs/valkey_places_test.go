package dbs

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/topology"
)

func TestPriorityByRegion(t *testing.T) {
	for _, c := range []struct {
		region, home string
		across       bool
		want         int
	}{
		{"eu", "eu", true, 100},
		{"us", "eu", true, 200},
		{"us", "eu", false, 0}, // never
		{"eu", "eu", false, 100},
		{"", "eu", true, 100}, // not labelled
		{"us", "", true, 100},
	} {
		if got := valkeyPriority(c.region, c.home, c.across); got != c.want {
			t.Errorf("%q at home %q, across %v: %d, want %d", c.region, c.home, c.across, got, c.want)
		}
	}
}

func TestSentinelTimeoutByDistance(t *testing.T) {
	for far, want := range map[time.Duration]time.Duration{
		0:                      5 * time.Second,
		2 * time.Millisecond:   5 * time.Second,
		250 * time.Millisecond: 5 * time.Second,
		400 * time.Millisecond: 8 * time.Second,
	} {
		if got := sentinelDownAfter(far); got != want {
			t.Errorf("%v apart: %v, want %v", far, got, want)
		}
	}
}

// A majority of three sentinels survives a lost region only across three.
func TestSentinelsSurviveALostRegion(t *testing.T) {
	for name, c := range map[string]struct {
		others, available []string
		across            bool
		want              []string
	}{
		"one region":             {nil, []string{"eu"}, true, []string{"eu"}},
		"copy in us, ap has one": {[]string{"us"}, []string{"ap", "eu", "us"}, true, []string{"eu", "us", "ap"}},
		"only two regions":       {[]string{"us"}, []string{"eu", "us"}, true, []string{"eu"}},
		"switched off":           {[]string{"us"}, []string{"ap", "eu", "us"}, false, []string{"eu"}},
		"no distant copy":        {nil, []string{"ap", "eu", "us"}, true, []string{"eu"}},
	} {
		if got := sentinelRegions("eu", c.others, c.available, c.across); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// asked answers on ip:port with what reply gives for a command, and keeps
// what it was asked.
type asked struct {
	mu   sync.Mutex
	list []string
}

func (f *asked) has(command string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.list, func(c string) bool { return strings.EqualFold(c, command) })
}

func listenAsked(t *testing.T, ip string, port int, reply func(args []string) string) *asked {
	t.Helper()
	ln, err := net.Listen("tcp", addr(ip, port))
	if err != nil {
		t.Skipf("no address to fake Valkey on: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	f := &asked{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					args, err := readCommand(r)
					if err != nil {
						return
					}
					f.mu.Lock()
					f.list = append(f.list, strings.Join(args, " "))
					f.mu.Unlock()
					if _, err := io.WriteString(c, reply(args)); err != nil {
						return
					}
				}
			}()
		}
	}()
	return f
}

// readCommand reads one command in the Redis protocol.
func readCommand(r *bufio.Reader) ([]string, error) {
	length := func(prefix string) (int, error) {
		line, err := r.ReadString('\n')
		if err != nil {
			return 0, err
		}
		return strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(line), prefix))
	}
	n, err := length("*")
	if err != nil {
		return nil, err
	}
	var args []string
	for range n {
		size, err := length("$")
		if err != nil {
			return nil, err
		}
		b := make([]byte, size+2)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		args = append(args, string(b[:size]))
	}
	return args, nil
}

// The probe tells a distant replica to come last and gives a sentinel on a
// slow line more patience, both without a restart.
func TestProbeSetsPriorityAndTimeout(t *testing.T) {
	ctx := context.Background()
	m, now := testManager(t, true)
	v, err := m.Create(ctx, CreateRequest{Name: "cache", Engine: EngineValkey, Actor: "test",
		Spec: Spec{Memory: Range{Min: 64, Max: 64}, Replicas: Range{Min: 1, Max: 1}, HomeRegion: "eu"}})
	if err != nil {
		t.Fatal(err)
	}
	m.nodes.Added(store.Node{ID: "node_2", Name: "w2", Status: store.NodeReady, StatusAt: now})
	m.nodes.SetPlace(ctx, "node_1", topology.Place{Region: "eu"})
	m.nodes.SetPlace(ctx, "node_2", topology.Place{Region: "us"})
	m.Distances = func(context.Context) map[[2]string]time.Duration {
		return map[[2]string]time.Duration{{"node_1", "node_2"}: 400 * time.Millisecond}
	}
	replica := listenAsked(t, "127.83.0.61", Port, func(args []string) string {
		switch strings.ToUpper(args[0]) {
		case "HELLO":
			return "-ERR unknown command\r\n"
		case "INFO":
			return bulk("role:slave\r\nslave_priority:100\r\nmaster_link_status:up\r\n")
		}
		return "+OK\r\n"
	})
	sentinel := listenAsked(t, "127.83.0.62", SentinelPort, func(args []string) string {
		switch {
		case strings.EqualFold(args[0], "HELLO"):
			return "-ERR unknown command\r\n"
		case strings.EqualFold(args[0], "SENTINEL") && strings.EqualFold(args[1], "MASTER"):
			out := "*4\r\n"
			for _, s := range []string{"ip", "m0." + v.Host, "down-after-milliseconds", "5000"} {
				out += bulk(s)
			}
			return out
		}
		return "+OK\r\n"
	})
	for _, x := range []struct {
		id, kind, node, ip string
		ordinal            int
	}{
		{MemberPrefix + "2", KindData, "node_2", "127.83.0.61", 1},
		{SentinelPrefix + "1", KindSentinel, "node_1", "127.83.0.62", 0},
	} {
		mb := store.DatabaseMember{ID: x.id, DatabaseID: v.ID, Kind: x.kind, Ordinal: x.ordinal, NodeID: x.node,
			Desired: "running", State: store.TaskPending, CreatedAt: now}
		if err := m.st.CreateDatabaseMember(ctx, mb); err != nil {
			t.Fatal(err)
		}
		mb.IP, mb.State = x.ip, store.TaskRunning
		if err := m.st.UpdateDatabaseMember(ctx, mb, now); err != nil {
			t.Fatal(err)
		}
	}
	m.probe(ctx, mustDB(t, m, v.ID))
	if !replica.has("config set replica-priority 200") {
		t.Errorf("replica was asked: %v", replica.list)
	}
	if !sentinel.has("sentinel set cache down-after-milliseconds 8000") {
		t.Errorf("sentinel was asked: %v", sentinel.list)
	}
}

// A distant copy that could never take over is said so, not discovered.
func TestViewSaysWhenALostRegionCannotBeSurvived(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	second := f.addMember(t, MemberPrefix+"2", 1)
	second.NodeID = "node_2"
	f.m.nodes.Added(store.Node{ID: "node_2", Name: "w2", Status: store.NodeReady, StatusAt: f.now})
	f.m.nodes.Added(store.Node{ID: "node_3", Name: "w3", Status: store.NodeReady, StatusAt: f.now})
	f.m.nodes.SetPlace(ctx, "node_1", topology.Place{Region: "eu"})
	f.m.nodes.SetPlace(ctx, "node_2", topology.Place{Region: "us"})
	f.m.nodes.SetPlace(ctx, "node_3", topology.Place{Region: "ap"})
	f.d.State = encode(State{Home: "eu"})
	etcd := func(i int, node string) {
		if err := f.m.st.CreateEtcdMember(ctx, store.EtcdMember{ID: fmt.Sprintf("%s%d", EtcdPrefix, i), Ordinal: i, NodeID: node,
			State: store.TaskRunning, CreatedAt: f.now}); err != nil {
			t.Fatal(err)
		}
	}
	etcd(0, "node_1")
	etcd(1, "node_1")
	etcd(2, "node_3")
	members := []store.DatabaseMember{f.mb, second}
	note := f.m.regionNote(ctx, f.d, f.spec, parseState(f.d.State), members)
	if !strings.Contains(note, "eu") || !strings.Contains(note, "etcd") {
		t.Fatalf("note: %q", note)
	}
	if err := f.m.st.DeleteEtcdMember(ctx, EtcdPrefix+"1"); err != nil {
		t.Fatal(err)
	}
	etcd(1, "node_2")
	if note := f.m.regionNote(ctx, f.d, f.spec, parseState(f.d.State), members); note != "" {
		t.Fatalf("spread over three regions: %q", note)
	}
	off := false
	spec := f.spec
	spec.FailoverAcrossRegions = &off
	if note := f.m.regionNote(ctx, f.d, spec, parseState(f.d.State), members); note != "" {
		t.Fatalf("takeover is off: %q", note)
	}
}
