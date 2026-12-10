package dbs

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// A replica that stopped streaming keeps the last position it received, so
// only the primary can say whether it still streams.
func TestReplicaStreaming(t *testing.T) {
	var primary, replica patroniStatus
	if err := json.Unmarshal([]byte(`{"state":"running","replication":[{"application_name":"m1","state":"streaming"},{"application_name":"m2","state":"catchup"},{"application_name":"m3","state":"backup"}]}`), &primary); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"state":"running","xlog":{"received_location":100}}`), &replica); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"m1": true, "m2": true, "m3": false, "m4": false} {
		if got := replicaStreaming(&primary, replica, name); got != want {
			t.Errorf("%s: streaming = %v", name, got)
		}
	}
	// With no primary to ask, what the replica received is all there is.
	if !replicaStreaming(nil, replica, "m4") {
		t.Error("no primary: a replica that received WAL is not up")
	}
	stopped := replica
	stopped.State = "stopped"
	if replicaStreaming(&primary, stopped, "m1") {
		t.Error("a stopped replica streams")
	}
}

// A replica that cannot stream asks S3 for the next WAL segment over and
// over, so it asks for little and seldom.
func TestArchiveRestoreAsksSparingly(t *testing.T) {
	d := store.Database{ID: "db_1", Name: "orders", Engine: EnginePostgres}
	spec := Spec{Postgres: &PostgresSpec{MaxConnections: 100}}
	params := func() map[string]any { return pgParameters(d, spec, State{MemoryMiB: 1024}) }
	if v, ok := params()["wal_retrieve_retry_interval"]; ok {
		t.Errorf("without backups: %v", v)
	}
	spec.Postgres.Backup = &PgBackupSpec{Endpoint: "e", Bucket: "bkt"}
	if v := params()["wal_retrieve_retry_interval"]; v != "30s" {
		t.Errorf("with backups: %v", v)
	}
	cfg := map[string]any{"postgresql": map[string]any{"parameters": map[string]any{}}}
	archiveConfig(cfg, spec, State{})
	cmd := cfg["postgresql"].(map[string]any)["recovery_conf"].(map[string]string)["restore_command"]
	// One segment per call: fetching ahead asks for ten that are not there.
	if !strings.HasPrefix(cmd, "WALG_DOWNLOAD_CONCURRENCY=1 ") {
		t.Errorf("restore_command: %s", cmd)
	}
}

func TestViewTrouble(t *testing.T) {
	up := Member{Name: "m0", Kind: KindData, Role: "primary", State: store.TaskRunning, LinkUp: true}
	stuck := Member{Name: "m1", Kind: KindData, Role: "replica", State: store.TaskRunning}
	dead := Member{Name: "m2", Kind: KindData, State: store.TaskFailed}
	if got := (View{Members: []Member{up}}).Trouble(); got != "" {
		t.Errorf("healthy: %q", got)
	}
	if got := (View{Members: []Member{up, stuck}}).Trouble(); got != "replica m1 is not replicating from the primary" {
		t.Errorf("stuck replica: %q", got)
	}
	if got := (View{Members: []Member{up, stuck, dead}}).Trouble(); got != "1 of 3 members not running (m2); replica m1 is not replicating from the primary" {
		t.Errorf("both: %q", got)
	}
}
