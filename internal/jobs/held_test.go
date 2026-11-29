package jobs

import (
	"context"
	"errors"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// During a recovery no scheduled or manual job starts; builds, which bring
// missing images back, still do.
func TestHeldJobsDoNotStart(t *testing.T) {
	ctx := context.Background()
	m := &Manager{Hold: func(kind string) bool { return kind == "jobs" }}
	m.schedule(ctx) // touches nothing
	svc := store.Service{ID: "svc_1"}
	m.ServiceHeld = func(context.Context, string) (string, bool) { return "recovering", true }
	for _, target := range []runTarget{{jobName: "migrate"}, {service: &svc}} {
		if _, err := m.start(ctx, target, "manual", 1, ""); !errors.Is(err, backup.ErrRecovering) {
			t.Errorf("%+v: %v", target, err)
		}
	}
	if err := m.held(ctx, runTarget{service: &svc}, TriggerBuild); err != nil {
		t.Errorf("a build: %v", err)
	}
	m.ServiceHeld = func(context.Context, string) (string, bool) { return "", false }
	if err := m.held(ctx, runTarget{service: &svc}, "pre-deploy"); err != nil {
		t.Errorf("a released service's hook: %v", err)
	}
	m.Hold = func(string) bool { return true } // a drill
	if err := m.held(ctx, runTarget{service: &svc}, TriggerBuild); !errors.Is(err, backup.ErrRecovering) {
		t.Errorf("a build in a drill: %v", err)
	}
}
