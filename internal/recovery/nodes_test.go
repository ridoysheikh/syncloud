package recovery

import (
	"slices"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func TestNodeReport(t *testing.T) {
	tr := &NodeTracker{}
	connect := func(id string, lists bool, volumes ...string) {
		tr.Hooks().OnConnect(agentgw.Conn{Node: store.Node{ID: id}, Hello: &agentv1.Hello{ReportsVolumes: lists, Volumes: volumes}})
	}
	connect("node_1", true)
	connect("node_2", true, "syncloud-db-db_x-m1")
	connect("node_3", false) // an older agent
	r := tr.Report([]nodes.View{{ID: "node_1", Connected: true}, {ID: "node_2", Connected: true}, {ID: "node_3", Connected: true}, {ID: "node_4"}})
	slices.Sort(r.All)
	if !slices.Equal(r.All, []string{"node_1", "node_2", "node_3", "node_4"}) || len(r.Connected) != 3 || r.Connected["node_4"] {
		t.Errorf("%+v", r)
	}
	if v, ok := r.Volumes["node_1"]; !ok || len(v) != 0 || !r.Volumes["node_2"]["syncloud-db-db_x-m1"] {
		t.Errorf("volumes %+v", r.Volumes)
	}
	if _, ok := r.Volumes["node_3"]; ok {
		t.Error("an agent that cannot list volumes is taken to have none")
	}
	if _, ok := r.Volumes["node_4"]; ok {
		t.Error("a node that never reported")
	}
}
