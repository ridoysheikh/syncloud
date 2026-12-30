package replica

import (
	"context"
	"crypto/tls"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	controlv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/control/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// slowStandby is a standby that confirms only when told to.
type slowStandby struct {
	t      *testing.T
	stream controlv1.ControlService_FollowClient
	copied chan Position
}

func (c *cluster) slowStandby(cfg *tls.Config) *slowStandby {
	t := c.t
	t.Helper()
	conn, err := grpc.NewClient(c.addr, grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); conn.Close() })
	stream, err := controlv1.NewControlServiceClient(conn).Follow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&controlv1.FollowRequest{Kind: &controlv1.FollowRequest_Hello_{Hello: &controlv1.FollowRequest_Hello{}}}); err != nil {
		t.Fatal(err)
	}
	s := &slowStandby{t: t, stream: stream, copied: make(chan Position, 8)}
	go func() {
		for {
			msg, err := stream.Recv()
			if err != nil {
				return
			}
			if m := msg.GetCopied(); m != nil {
				s.copied <- unwire(m.Position)
			}
		}
	}()
	return s
}

func (s *slowStandby) ack(at Position) {
	if err := s.stream.Send(&controlv1.FollowRequest{Kind: &controlv1.FollowRequest_Ack_{Ack: &controlv1.FollowRequest_Ack{Position: wire(at)}}}); err != nil {
		s.t.Fatal(err)
	}
}

// ready waits for the first copy and confirms it.
func (s *slowStandby) ready(c *cluster) {
	select {
	case at := <-s.copied:
		s.ack(at)
		until(s.t, "the copy to be confirmed", func() bool { return c.svc.Copies() == 1 })
	case <-time.After(10 * time.Second):
		s.t.Fatal("no copy arrived")
	}
}

// confirm starts a wait and returns a channel closed when it ends.
func (c *cluster) confirm() <-chan struct{} {
	done := make(chan struct{})
	go func() { defer close(done); c.svc.Confirm(context.Background()) }()
	return done
}

func within(done <-chan struct{}, d time.Duration) bool {
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func TestAnswerWaitsForTheStandby(t *testing.T) {
	c := newCluster(t)
	c.svc.Limit = 10 * time.Second
	c.write(3, 100)
	s := c.slowStandby(c.node("ctl-1", store.ControllerStandby))
	s.ready(c)

	c.write(1, 100)
	done := c.confirm()
	if within(done, 300*time.Millisecond) {
		t.Fatal("answered before the standby had the change")
	}
	s.ack(c.src.End())
	if !within(done, 3*time.Second) {
		t.Fatal("still waiting after the standby had everything")
	}
}

func TestNoStandbyNoWait(t *testing.T) {
	c := newCluster(t)
	c.svc.Limit = 10 * time.Second
	c.write(3, 100)
	if !within(c.confirm(), time.Second) {
		t.Fatal("waited with no standby")
	}
	// One that is still being sent its first copy is not waited for.
	c.slowStandby(c.node("ctl-1", store.ControllerStandby))
	c.write(1, 100)
	if !within(c.confirm(), time.Second) {
		t.Fatal("waited for a standby without a copy")
	}
	if _, behind := c.svc.Behind(); behind {
		t.Fatal("reported a standby behind")
	}
}

func TestSlowStandbyDoesNotBlockTwice(t *testing.T) {
	c := newCluster(t)
	c.svc.Limit = 500 * time.Millisecond
	c.write(3, 100)
	s := c.slowStandby(c.node("ctl-1", store.ControllerStandby))
	s.ready(c)

	c.write(1, 100)
	done := c.confirm()
	if within(done, 300*time.Millisecond) || !within(done, 3*time.Second) {
		t.Fatal("the first wait should end at the limit")
	}
	if _, behind := c.svc.Behind(); !behind {
		t.Fatal("the slow standby is not reported")
	}
	c.write(1, 100)
	if !within(c.confirm(), 200*time.Millisecond) {
		t.Fatal("waited for the slow standby a second time")
	}

	s.ack(c.src.End())
	until(t, "the standby to have caught up", func() bool { _, behind := c.svc.Behind(); return !behind })
	c.write(1, 100)
	done = c.confirm()
	if within(done, 200*time.Millisecond) {
		t.Fatal("a standby that caught up is not waited for")
	}
}

// Before a hand-over, the chosen standby must have everything.
func TestReachWaitsForTheChosenStandby(t *testing.T) {
	c := newCluster(t)
	c.write(3, 100)
	s := c.slowStandby(c.node("ctl-1", store.ControllerStandby))
	s.ready(c)
	c.write(1, 100)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := c.svc.Reach(ctx, "node_ctl-1"); err == nil {
		t.Fatal("reached before the standby had the change")
	}
	if err := c.svc.Reach(context.Background(), "node_ctl-2"); err == nil {
		t.Fatal("reached a standby that is not connected")
	}
	done := make(chan error, 1)
	go func() { done <- c.svc.Reach(context.Background(), "node_ctl-1") }()
	time.Sleep(100 * time.Millisecond)
	s.ack(c.src.End())
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("still waiting after the standby had everything")
	}
}
