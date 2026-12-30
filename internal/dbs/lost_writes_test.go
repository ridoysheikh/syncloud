package dbs

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// fakePatroni answers /patroni on ip with whatever body says now.
func fakePatroni(t *testing.T, ip string, body *string) {
	t.Helper()
	ln, err := net.Listen("tcp", ip+":8008")
	if err != nil {
		t.Skipf("no address to fake Patroni on: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, *body) })}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// A new primary that was behind the old one says so: those writes are
// discarded when the old one returns.
func TestFailoverReportsWritesLeftBehind(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	second := f.addMember(t, MemberPrefix+"2", 1)
	members := []store.DatabaseMember{f.mb, second}
	bodies := []*string{new(string), new(string)}
	for i := range members {
		members[i].IP = fmt.Sprintf("127.83.0.%d", 41+i)
		members[i].State = store.TaskRunning
		if err := f.m.st.UpdateDatabaseMember(ctx, members[i], f.now); err != nil {
			t.Fatal(err)
		}
		fakePatroni(t, members[i].IP, bodies[i])
	}
	st := f.st
	st.Bootstrapped, st.Primary = true, 0

	*bodies[0] = `{"role":"primary","state":"running","xlog":{"location":5000}}`
	*bodies[1] = `{"role":"replica","state":"running","xlog":{"replayed_location":4000}}`
	f.m.probePostgres(ctx, f.d, st, f.sec, members)

	*bodies[0] = `{"role":"replica","state":"stopped"}`
	*bodies[1] = `{"role":"primary","state":"running","xlog":{"location":4000}}`
	f.m.probePostgres(ctx, f.d, st, f.sec, members)

	events, err := f.m.st.DatabaseEvents(ctx, f.d.ID, 20, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Kind == "failover" {
			if !strings.Contains(e.Reason, "1000 bytes behind m0") {
				t.Fatalf("reason: %q", e.Reason)
			}
			return
		}
	}
	t.Fatalf("no failover event: %+v", events)
}
