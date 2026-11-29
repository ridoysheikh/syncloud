package alerts

import (
	"context"
	"errors"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

func TestHeldSendsNothing(t *testing.T) {
	m := &Manager{Hold: func(string) bool { return true }}
	if err := m.send(context.Background(), "webhook", ChannelConfig{URL: "http://127.0.0.1:1"}, Notification{}); !errors.Is(err, backup.ErrRecovering) {
		t.Errorf("%v", err)
	}
}
