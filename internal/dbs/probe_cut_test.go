package dbs

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// silent accepts connections on ip and never answers, like a server behind a
// cut link.
func silent(t *testing.T, address string) {
	t.Helper()
	ln, err := net.Listen("tcp", address)
	if err != nil {
		t.Skipf("no address to fake a cut server on: %v", err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { close(done); ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { <-done; c.Close() }()
		}
	}()
}

// Members that do not answer must not use up the time of the one that does:
// after a region is cut off, the new primary there is seen at once.
func TestProbeFindsThePrimaryPastSilentMembers(t *testing.T) {
	f := newPgFixture(t)
	members := []store.DatabaseMember{f.mb, f.addMember(t, MemberPrefix+"2", 1), f.addMember(t, MemberPrefix+"3", 2)}
	for i := range members {
		members[i].IP = fmt.Sprintf("127.83.0.%d", 45+i)
		members[i].State = store.TaskRunning
		if err := f.m.st.UpdateDatabaseMember(context.Background(), members[i], f.now); err != nil {
			t.Fatal(err)
		}
	}
	silent(t, members[0].IP+":8008")
	silent(t, members[1].IP+":8008")
	body := `{"role":"primary","state":"running","xlog":{"location":5000}}`
	fakePatroni(t, members[2].IP, &body)
	st := f.st
	st.Bootstrapped, st.Primary = true, 0

	start := time.Now()
	f.m.probePostgres(context.Background(), f.d, st, f.sec, members)
	if l := f.m.liveOf(members[2].ID); l == nil || l.Role != "master" || l.Error != "" {
		t.Fatalf("the member that answers: %+v", l)
	}
	d, err := f.m.st.DatabaseByID(context.Background(), f.d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := parseState(d.State).Primary; got != 2 {
		t.Errorf("primary %d, want 2", got)
	}
	if took := time.Since(start); took > 6*time.Second {
		t.Errorf("took %s", took)
	}
}
