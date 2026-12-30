package system

import (
	"io"
	"log/slog"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/events"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// placed connects nodes and returns the specs each was told to run and the
// tasks each was told to remove.
func placed(c Config, running []string, nodes ...string) (map[string]map[string]*agentv1.TaskSpec, map[string][]string) {
	m := NewManager(nil, events.NewBus(), slog.New(slog.NewTextHandler(io.Discard, nil)), c)
	specs, removed := map[string]map[string]*agentv1.TaskSpec{}, map[string][]string{}
	m.Deliver = func(node string, msg *agentv1.ConnectResponse) error {
		if r := msg.GetRunTask(); r != nil {
			if specs[node] == nil {
				specs[node] = map[string]*agentv1.TaskSpec{}
			}
			specs[node][r.Spec.TaskId] = r.Spec
		}
		if s := msg.GetStopTask(); s != nil {
			removed[node] = append(removed[node], s.TaskId)
		}
		return nil
	}
	hello := &agentv1.Hello{}
	for _, id := range running {
		hello.Tasks = append(hello.Tasks, &agentv1.TaskStatus{TaskId: id})
	}
	for _, n := range nodes {
		m.Hooks().OnConnect(agentgw.Conn{Node: store.Node{ID: n, Name: n}, Hello: hello})
	}
	return specs, removed
}

// Every control server runs a registry on the same bucket, with the same
// spec as the leader's, so that a takeover restarts nothing.
func TestControlServersRunARegistry(t *testing.T) {
	s3 := &RegistryS3{URL: "https://s3.example", Bucket: "images", AccessKeyID: "k", SecretAccessKey: "s"}
	c := Config{Node: "ctl-0", Peers: []string{"s1"}, RegistryS3: s3, TraefikToken: "t", ControllerURL: "http://127.0.0.1:8080", RegistryTokenCert: "/var/lib/syncloud/registry/registry-token.crt"}
	specs, removed := placed(c, []string{"sys-traefik", "sys-registry"}, "ctl-0", "s1", "w1")
	lead, peer := specs["ctl-0"]["sys-registry"], specs["s1"]["sys-registry"]
	if lead == nil || peer == nil || !proto.Equal(lead, peer) {
		t.Fatalf("leader %v\nstandby %v\nwant the same registry on both", lead, peer)
	}
	// And the stores a copy of the metrics and logs is written to.
	for _, id := range []string{"sys-victoriametrics", "sys-victorialogs"} {
		if !proto.Equal(specs["s1"][id], specs["ctl-0"][id]) {
			t.Errorf("standby %s: %v", id, specs["s1"][id])
		}
	}
	if len(specs["s1"]) != 3 || specs["w1"] != nil {
		t.Errorf("standby runs %d system tasks, a worker %d", len(specs["s1"]), len(specs["w1"]))
	}
	// Without it a push that reaches two registries fails.
	if lead.Env["REGISTRY_HTTP_SECRET"] == "" {
		t.Error("registries behind one name need one upload secret")
	}
	if got := removed["s1"]; !slices.Equal(got, []string{"sys-traefik"}) {
		t.Errorf("removed from the standby: %v, want only the leader's load balancer", got)
	}
	// A takeover: s1 leads and ctl-0 is the standby. Same spec.
	c.Node, c.Peers = "s1", []string{"ctl-0"}
	after, _ := placed(c, nil, "s1", "ctl-0")
	if !proto.Equal(after["s1"]["sys-registry"], lead) || !proto.Equal(after["ctl-0"]["sys-registry"], lead) {
		t.Error("the registry's spec changed with the leader")
	}
}

// One registry, as before, while the images are on the controller's disk or
// there is no standby.
func TestOneRegistryWithoutSharedStorage(t *testing.T) {
	specs, removed := placed(Config{Node: "ctl-0", Peers: []string{"s1"}, TraefikToken: "t"}, []string{"sys-registry"}, "ctl-0", "s1")
	if specs["s1"]["sys-registry"] != nil || !slices.Equal(removed["s1"], []string{"sys-registry"}) {
		t.Errorf("standby runs %v, removed %v", specs["s1"], removed["s1"])
	}
	alone, _ := placed(Config{Node: "ctl-0", RegistryS3: &RegistryS3{URL: "https://s3.example", Bucket: "images"}, TraefikToken: "t"}, nil, "ctl-0")
	if v, ok := alone["ctl-0"]["sys-registry"].Env["REGISTRY_HTTP_SECRET"]; ok {
		t.Errorf("a single registry's spec changed: secret %q", v)
	}
}
