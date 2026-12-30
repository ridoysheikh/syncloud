package dbs

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// A dead server holds members of many databases: asking them must not add up,
// or the last database waits minutes to be told of its new primary.
func TestSilentMembersDoNotAddUp(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	dbs := []store.Database{f.d}
	for i := 2; i <= 4; i++ {
		v, err := f.m.Create(ctx, CreateRequest{Name: fmt.Sprintf("orders%d", i), Engine: EnginePostgres, Actor: "test",
			Spec: Spec{Postgres: &PostgresSpec{Backup: &PgBackupSpec{Endpoint: "s3", Bucket: "pg-backups"}}}})
		if err != nil {
			t.Fatal(err)
		}
		d, err := f.m.st.DatabaseByID(ctx, v.ID)
		if err != nil {
			t.Fatal(err)
		}
		dbs = append(dbs, d)
	}
	for i, d := range dbs {
		ip := fmt.Sprintf("127.83.0.%d", 81+i)
		ln, err := net.Listen("tcp", ip+":8008")
		if err != nil {
			t.Skipf("no address to fake Patroni on: %v", err)
		}
		hang := make(chan struct{})
		srv := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-hang:
			case <-r.Context().Done():
			}
		})}
		go srv.Serve(ln)
		t.Cleanup(func() { close(hang); srv.Close() })
		mb := store.DatabaseMember{ID: fmt.Sprintf("%s9%d", MemberPrefix, i), DatabaseID: d.ID, Kind: KindData, Ordinal: 7, NodeID: "node_1",
			Desired: "running", State: store.TaskPending, CreatedAt: f.now}
		if err := f.m.st.CreateDatabaseMember(ctx, mb); err != nil {
			t.Fatal(err)
		}
		mb.State, mb.IP = store.TaskRunning, ip
		if err := f.m.st.UpdateDatabaseMember(ctx, mb, f.now); err != nil {
			t.Fatal(err)
		}
	}
	// etcd is there already, so the round has nothing to place.
	em := store.EtcdMember{ID: EtcdPrefix + "1", NodeID: "node_1", State: store.TaskPending,
		Cluster: "e0=" + etcdPeerURL(0), NewCluster: true, CreatedAt: f.now}
	if err := f.m.st.CreateEtcdMember(ctx, em); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	f.m.probeAll(ctx)
	if took := time.Since(start); took > 2*askFor {
		t.Errorf("four databases with a silent member took %s", took.Round(time.Second))
	}
	for i := range dbs {
		if l := f.m.liveOf(fmt.Sprintf("%s9%d", MemberPrefix, i)); l == nil || l.Error == "" {
			t.Errorf("database %d: the silent member was not asked: %+v", i, l)
		}
	}
}
