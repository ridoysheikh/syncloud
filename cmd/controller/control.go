package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/ridoysheikh/syncloud/internal/ha"
	"github.com/ridoysheikh/syncloud/internal/replica"
)

// control is the API's view of the standbys (api.Control). h is nil on a
// controller that has never had one.
type control struct {
	h    *standbys
	stop context.CancelFunc
	log  *slog.Logger
}

const (
	// answerGrace lets an answer reach its client before what it asked for
	// ends this process.
	answerGrace = time.Second
	reachLimit  = 5 * time.Second
)

func (c *control) Progress() map[string]replica.Progress {
	if c.h != nil {
		if svc := c.h.copier.Load(); svc != nil {
			return svc.Progress()
		}
	}
	return nil
}

// History is the standby that has a copy of the metrics and logs, and since
// when.
func (c *control) History() (string, time.Time) {
	if c.h != nil {
		if copies := c.h.copies.Load(); copies != nil {
			return copies.history()
		}
	}
	return "", time.Time{}
}

// Changed restarts a controller that was alone, so that it takes its part
// among the others. One that has standbys already notices by itself.
func (c *control) Changed() {
	if c.h == nil {
		c.log.Info("standby controllers added: restarting")
		time.AfterFunc(answerGrace, c.stop)
	}
}

func (c *control) HandOver(ctx context.Context, node string) error {
	if c.h == nil || c.h.node == nil {
		return errors.New("the controller is restarting with its new standby: try again in a moment")
	}
	svc := c.h.copier.Load()
	to := ""
	for _, v := range c.h.cluster.Voters {
		if v.Name == node && v.Role == ha.Standby {
			to = v.ID
		}
	}
	if svc == nil || to == "" {
		return errors.New(node + " is not ready: try again in a moment")
	}
	if len(c.h.cluster.Voters) < 3 {
		return errors.New("with two controllers there is no vote to hand over in: add a witness, or stop this controller and run `syncloud-controller take-over` on " + node)
	}
	ctx, cancel := context.WithTimeout(ctx, reachLimit)
	defer cancel()
	if err := svc.Reach(ctx, node); err != nil {
		return err
	}
	// Leading ends this process (and systemd starts it again as a standby).
	time.AfterFunc(answerGrace, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.h.node.HandOver(ctx, to); err != nil {
			c.log.Error("hand over to "+node, "err", err)
		}
	})
	return nil
}
