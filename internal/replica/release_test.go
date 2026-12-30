package replica

import (
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// A standby older than the leader, or than the release being installed, is
// told to upgrade; one that is current is left alone.
func TestOlderStandbyIsToldToUpgrade(t *testing.T) {
	c := newCluster(t)
	c.svc.Version = "1.5.0"
	c.write(3, 100)

	old := make(chan string, 4)
	f, _ := c.followerWith(c.node("ctl-1", store.ControllerStandby), "1.4.0", func(v string) { old <- v })
	select {
	case v := <-old:
		if v != "1.5.0" {
			t.Fatalf("told to run %s", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the older standby was not told")
	}
	until(t, "the copy", c.caughtUp(f))
	if p := c.svc.Progress()["node_ctl-1"]; p.Version != "1.4.0" {
		t.Fatalf("progress: %+v", p)
	}
	// Each release is named once per connection.
	time.Sleep(300 * time.Millisecond)
	if len(old) != 0 {
		t.Fatal("told again")
	}
	c.svc.Upgrade("1.6.0")
	select {
	case v := <-old:
		if v != "1.6.0" {
			t.Fatalf("told to run %s", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not told about the release being installed")
	}

	current := make(chan string, 4)
	g, _ := c.followerWith(c.node("ctl-2", store.ControllerStandby), "1.6.0", func(v string) { current <- v })
	until(t, "the second copy", c.caughtUp(g))
	time.Sleep(300 * time.Millisecond)
	if len(current) != 0 {
		t.Fatalf("a current standby was told to run %s", <-current)
	}
}
