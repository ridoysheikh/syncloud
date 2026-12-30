package dbs

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func TestTimingsLocalUnchanged(t *testing.T) {
	for _, rtt := range []time.Duration{0, 5 * time.Millisecond, 19 * time.Millisecond, 80 * time.Millisecond, 100 * time.Millisecond} {
		if h, e := etcdTimings(rtt); h != 0 || e != 0 {
			t.Errorf("%s: %s %s, want etcd's own", rtt, h, e)
		}
	}
	m, _ := testManager(t, true)
	spec := m.etcdSpec(store.EtcdMember{NodeID: "node_1"})
	if slices.ContainsFunc(spec.Command, func(a string) bool {
		return strings.HasPrefix(a, "--heartbeat-interval") || strings.HasPrefix(a, "--election-timeout")
	}) {
		t.Errorf("a local cluster was retuned: %v", spec.Command)
	}
}

func TestTimingsAcrossTheOcean(t *testing.T) {
	for rtt, want := range map[time.Duration][2]time.Duration{
		250 * time.Millisecond: {250 * time.Millisecond, 2500 * time.Millisecond},
		150 * time.Millisecond: {150 * time.Millisecond, 1500 * time.Millisecond},
		900 * time.Millisecond: {500 * time.Millisecond, 5 * time.Second},
	} {
		if h, e := etcdTimings(rtt); h != want[0] || e != want[1] {
			t.Errorf("%s: %s %s, want %s %s", rtt, h, e, want[0], want[1])
		}
	}
}

// answeringEtcd answers like a healthy three-member etcd, on a loopback address
// of its own so it can have etcd's port.
func answeringEtcd(t *testing.T) string {
	t.Helper()
	const ip = "127.83.0.2"
	l, err := net.Listen("tcp", net.JoinHostPort(ip, "2379"))
	if err != nil {
		t.Skip("cannot listen for a fake etcd:", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{"token": "t"}
		if r.URL.Path == "/v3/cluster/member/list" {
			var members []etcdListed
			for i := range etcdSize {
				members = append(members, etcdListed{ID: string(rune('1' + i)), Name: etcdName(i), PeerURLs: []string{etcdPeerURL(i)}})
			}
			out["members"] = members
		}
		_ = json.NewEncoder(w).Encode(out)
	})}
	go srv.Serve(l)
	t.Cleanup(func() { _ = srv.Close() })
	return ip
}

func TestOneMemberAtATime(t *testing.T) {
	ctx := context.Background()
	m, start := testManager(t, true)
	ip := answeringEtcd(t)
	if err := m.st.SetSetting(ctx, etcdAuthKey, "1"); err != nil {
		t.Fatal(err)
	}
	now := start
	m.now = func() time.Time { return now }
	for i, id := range []string{"node_1", "node_2", "node_3"} {
		if i > 0 {
			m.nodes.Added(store.Node{ID: id, Name: "w" + id[5:], Status: store.NodeReady, StatusAt: start})
			m.nodes.Connected(ctx, id, nodes.Info{})
		}
		mb := store.EtcdMember{ID: EtcdPrefix + id[5:], Ordinal: i, NodeID: id, State: store.TaskRunning, IP: ip, MemberID: string(rune('1' + i)),
			Cluster: "e0=" + etcdPeerURL(0), CreatedAt: start.Add(-time.Hour)}
		if err := m.st.CreateEtcdMember(ctx, mb); err != nil {
			t.Fatal(err)
		}
		mb.SpecHash = specHash(m.etcdSpec(mb))
		if err := m.st.UpdateEtcdMember(ctx, mb, start.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	far := 250 * time.Millisecond
	m.Distances = func(context.Context) map[[2]string]time.Duration {
		return map[[2]string]time.Duration{{"node_1", "node_2"}: far, {"node_1", "node_3"}: far, {"node_2", "node_3"}: 2 * time.Millisecond}
	}
	// retimed is how many members were sent the new timings.
	retimed := func() (n int) {
		t.Helper()
		members, err := m.st.EtcdMembers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, mb := range members {
			if mb.UpdatedAt.After(start.Add(-time.Minute)) {
				n++
			}
		}
		return n
	}
	m.reconcileEtcd(ctx)
	if retimed() != 0 {
		t.Fatal("one slow measurement restarted a member")
	}
	now = now.Add(11 * time.Minute)
	m.reconcileEtcd(ctx)
	if got := retimed(); got != 1 {
		t.Fatalf("%d members changed at once", got)
	}
	m.reconcileEtcd(ctx)
	if got := retimed(); got != 1 {
		t.Fatalf("%d members changed before the first had settled", got)
	}
	now = now.Add(time.Minute)
	m.reconcileEtcd(ctx)
	if got := retimed(); got != 2 {
		t.Fatalf("%d members changed after the first settled", got)
	}
	cmd := m.etcdSpec(store.EtcdMember{NodeID: "node_1"}).Command
	if !slices.Contains(cmd, "--heartbeat-interval=250") || !slices.Contains(cmd, "--election-timeout=2500") {
		t.Fatalf("command %v", cmd)
	}
	// A somewhat slower line is not worth another round of restarts.
	far = 450 * time.Millisecond
	now = now.Add(time.Hour)
	m.reconcileEtcd(ctx)
	now = now.Add(11 * time.Minute)
	m.reconcileEtcd(ctx)
	if !slices.Contains(m.etcdSpec(store.EtcdMember{NodeID: "node_1"}).Command, "--heartbeat-interval=250") {
		t.Fatal("retimed for less than twice the difference")
	}
}

func TestMembersSpreadOverRegions(t *testing.T) {
	view := func(name, region, zone string) nodes.View {
		v := nodes.View{Name: name}
		v.Region, v.Zone = region, zone
		return v
	}
	all := []nodes.View{view("eu1", "eu", "a"), view("eu2", "eu", "b"), view("eu3", "eu", "a"), view("us1", "us", "a"), view("x", "", "")}
	got := etcdAvoid(all, []string{"eu1"})
	want := [][]string{{"eu1", "eu2", "eu3"}, {"eu1", "eu3"}, {"eu1"}}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if !slices.Equal(got[i], want[i]) {
			t.Errorf("choice %d avoids %v, want %v", i, got[i], want[i])
		}
	}
	if got := etcdAvoid(all, nil); len(got[0]) != 0 {
		t.Errorf("the first member avoids %v", got[0])
	}
}
