package execrelay

import (
	"context"
	"testing"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

func TestWaitReportsHowTheCommandEnded(t *testing.T) {
	for name, c := range map[string]struct {
		last  *agentv1.ExecOutput // nil: closed without saying
		fails bool
	}{
		"done":            {&agentv1.ExecOutput{Exited: true}, false},
		"exit 1":          {&agentv1.ExecOutput{Exited: true, ExitCode: 1}, true},
		"could not start": {&agentv1.ExecOutput{Exited: true, Error: "no such container"}, true},
		"session lost":    {nil, true},
	} {
		s := &Session{Out: make(chan *agentv1.ExecOutput, 2)}
		s.Out <- &agentv1.ExecOutput{Data: []byte("noise")}
		if c.last != nil {
			s.Out <- c.last
		}
		close(s.Out)
		if err := s.Wait(context.Background()); (err != nil) != c.fails {
			t.Errorf("%s: %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (&Session{Out: make(chan *agentv1.ExecOutput)}).Wait(ctx); err == nil {
		t.Error("cancelled: no error")
	}
}
