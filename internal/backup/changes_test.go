package backup

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// changing is a manager with hourly backups, the first one taken, and a
// clock the test moves.
func changing(t *testing.T) (*Manager, *store.Store, *time.Time) {
	t.Helper()
	ctx := context.Background()
	s := s3test.New(t, "backups")
	m, st := newTestManager(t)
	now := time.Now().UTC().Truncate(time.Second)
	m.now = func() time.Time { return now }
	cfg := s3Config(s, "prod")
	cfg.IntervalMinutes, cfg.Retain = 60, 48
	if err := m.SetConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RunNow(ctx); err != nil {
		t.Fatal(err)
	}
	return m, st, &now
}

func did(t *testing.T, st *store.Store, action string) {
	t.Helper()
	if err := st.WriteAudit(context.Background(), store.AuditEvent{At: time.Now(), Action: action, Resource: "srn:syncloud:x"}); err != nil {
		t.Fatal(err)
	}
}

// Without a standby, a change reaches the storage within five minutes.
func TestChangeIsBackedUpWithinFiveMinutes(t *testing.T) {
	ctx := context.Background()
	m, st, now := changing(t)
	start := *now
	*now = start.Add(30 * time.Minute)
	did(t, st, "database:GetCredentials")
	did(t, st, "auth:Login")
	did(t, st, "project:ListProjects")
	if k := m.due(ctx, false); k != dueNot {
		t.Fatalf("reading changed nothing: %v", k)
	}
	did(t, st, "database:CreateDatabase")
	if k := m.due(ctx, false); k != dueChange {
		t.Fatalf("after a change: %v", k)
	}
	m.Alone = func() bool { return false } // a standby has it already
	if k := m.due(ctx, false); k != dueNot {
		t.Fatalf("with a standby: %v", k)
	}
	m.Alone = nil
	obj, err := m.run1(ctx, true)
	if err != nil || !isChangeBackup(obj.Name) {
		t.Fatalf("%v %v", obj.Name, err)
	}
	if k := m.due(ctx, false); k != dueNot {
		t.Fatalf("taken already: %v", k)
	}
	did(t, st, "service:UpdateService")
	*now = start.Add(32 * time.Minute)
	if k := m.due(ctx, false); k != dueNot {
		t.Fatalf("two minutes on: %v", k)
	}
	*now = start.Add(34 * time.Minute)
	if k := m.due(ctx, false); k != dueChange {
		t.Fatalf("four minutes on: %v", k)
	}
	// The hourly one is not put off by these.
	*now = start.Add(61 * time.Minute)
	if k := m.due(ctx, false); k != dueScheduled {
		t.Fatalf("an hour on: %v", k)
	}
}

func TestIdleMakesNoExtraRequests(t *testing.T) {
	ctx := context.Background()
	m, _, now := changing(t)
	start := *now
	for d := 10 * time.Second; d < time.Hour; d += 10 * time.Second {
		*now = start.Add(d)
		if k := m.due(ctx, false); k != dueNot {
			t.Fatalf("a backup after %v with nothing changed: %v", d, k)
		}
	}
}

// Backups made for changes are few and leave the others alone.
func TestChangeBackupsKeptApart(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	var objs []Object // newest first
	for i := range 40 {
		at := now.Add(-time.Duration(i) * 5 * time.Minute)
		objs = append(objs, Object{Name: backupName(at, true), CreatedAt: at})
	}
	hourly := Object{Name: backupName(now.Add(-5*time.Hour), false), CreatedAt: now.Add(-5 * time.Hour)}
	objs = append(objs, hourly)
	keep := keepBackups(objs, 3, 0, now)
	n := 0
	for name := range keep {
		if isChangeBackup(name) {
			n++
		}
	}
	if n != 12 || !keep[hourly.Name] || !keep[objs[0].Name] || keep[objs[12].Name] {
		t.Fatalf("kept %v", slices.Sorted(maps.Keys(keep)))
	}
}
