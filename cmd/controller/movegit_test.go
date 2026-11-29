package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/gitserver"
)

// The dump waits until the container made for the freeze runs and answers:
// not the old one, and not the new one before it is up.
func TestMoveGitWaitsForTheNewContainer(t *testing.T) {
	type seen struct {
		id, state string
		answers   bool
	}
	steps := []seen{
		{"old", "running", true}, // the settings are not applied yet
		{"", "removed", false},
		{"new", "starting", true},
		{"new", "running", false},
		{"new", "running", true},
	}
	at, applied, dumps := 0, false, 0
	g := &moveGit{
		container: func() (string, string) {
			if !applied {
				return "old", "running"
			}
			s := steps[min(at, len(steps)-1)]
			at++
			return s.id, s.state
		},
		answers: func(context.Context) bool { return steps[min(max(at-1, 0), len(steps)-1)].answers },
		apply:   func() { applied = true },
		dump: func(context.Context) (string, error) {
			dumps++
			if at < len(steps) {
				return "", errors.New("dumped too early")
			}
			if dumps == 1 {
				return "", gitserver.ErrDumping
			}
			return "d.sgd", nil
		},
		poll: time.Millisecond, limit: time.Second,
	}
	g.Changed()
	name, err := g.Dump(context.Background())
	if err != nil || name != "d.sgd" || dumps != 2 {
		t.Fatalf("%q %v after %d dumps, %d looks", name, err, dumps, at)
	}
	g.container = func() (string, string) { return "old", "running" }
	g.limit = 20 * time.Millisecond
	if _, err := g.Dump(context.Background()); err == nil {
		t.Error("a server that never came back was dumped")
	}
}
