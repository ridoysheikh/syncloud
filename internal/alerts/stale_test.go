package alerts

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/logs"
	"github.com/ridoysheikh/syncloud/internal/store"
)

type silentLogs struct{}

func (silentLogs) Count(context.Context, logs.Filter, string, time.Duration) ([]logs.Count, error) {
	return nil, nil
}

// staleSetup is a manager with one running service, svc_1.
func staleSetup(t *testing.T, rule Rule) (m *Manager, st *store.Store, now time.Time, eval func(want int, when string)) {
	t.Helper()
	ctx := context.Background()
	m, st = newTestManager(t)
	m.logs = silentLogs{}
	now = time.Now().UTC().Truncate(time.Second)
	clock := now
	m.now = func() time.Time { return clock }
	if err := st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", CreatedAt: now}, store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateService(ctx, store.Service{ID: "svc_1", EnvironmentID: "env_1", Name: "web", DesiredCount: 1, CreatedAt: now}, `{"v":1}`, "test"); err != nil {
		t.Fatal(err)
	}
	rule.Severity, rule.Enabled = "warning", true
	if _, err := m.PutRule(ctx, rule); err != nil {
		t.Fatal(err)
	}
	m.cursor = now.Add(-time.Second)
	eval = func(want int, when string) {
		t.Helper()
		clock = clock.Add(Interval)
		m.Evaluate(ctx)
		a, err := m.Active(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(a) != want {
			t.Fatalf("%s: %d active alerts, want %d: %+v", when, len(a), want, a)
		}
	}
	return m, st, now, eval
}

func scale(t *testing.T, st *store.Store, desired int, now time.Time) {
	t.Helper()
	if _, err := st.UpdateService(context.Background(), "svc_1", `{"v":1}`, desired, "test", now); err != nil {
		t.Fatal(err)
	}
}

func lastMessage(t *testing.T, st *store.Store) string {
	t.Helper()
	ev, err := st.ListAlertEvents(context.Background(), 1, "")
	if err != nil || len(ev) != 1 {
		t.Fatalf("events: %v %v", ev, err)
	}
	return ev[0].Message
}

func TestSilentLogRuleForgetsStoppedAndDeletedServices(t *testing.T) {
	_, st, now, eval := staleSetup(t, Rule{Name: "quiet", Type: "log", Text: "tick", Op: "<", Threshold: 1, Project: "shop", Service: "web"})
	eval(1, "a running service that logs nothing")
	scale(t, st, 0, now)
	eval(0, "the service is stopped")
	scale(t, st, 1, now)
	eval(1, "running again")
	if err := st.DeleteService(context.Background(), "svc_1"); err != nil {
		t.Fatal(err)
	}
	eval(0, "the service is deleted")
}

func TestDeploymentAlertResolvesWhenServiceIsStopped(t *testing.T) {
	ctx := context.Background()
	_, st, now, eval := staleSetup(t, Rule{Name: "deploys", Type: "deployment"})
	if err := st.StartDeployment(ctx, store.Deployment{ID: "dep_1", ServiceID: "svc_1", ToRev: 1, Status: store.DeployInProgress, StartedAt: now, Trigger: "manual"}); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishDeployment(ctx, "dep_1", store.DeployFailed, "boom", now); err != nil {
		t.Fatal(err)
	}
	eval(1, "after the failure")
	scale(t, st, 0, now)
	eval(0, "the service is stopped")
	if msg := lastMessage(t, st); !strings.Contains(msg, "stopped") {
		t.Fatal(msg)
	}
}

func TestBuildAlertResolvesWhenServiceNoLongerBuilds(t *testing.T) {
	ctx := context.Background()
	_, st, now, eval := staleSetup(t, Rule{Name: "builds", Type: "build"})
	if err := st.PutGitSource(ctx, store.GitSource{ID: "git_1", ServiceID: "svc_1", URL: "https://example.test/a.git", Branch: "main", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	b := store.Build{ID: "bld_1", ServiceID: "svc_1", SHA: "abc", Ref: "main", Trigger: "manual", Status: "failed", Image: "@registry/shop/web:abc", CreatedAt: now, FinishedAt: &now}
	if err := st.CreateBuild(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateBuild(ctx, b); err != nil {
		t.Fatal(err)
	}
	eval(1, "after the failure")
	if err := st.DeleteGitSource(ctx, "svc_1"); err != nil {
		t.Fatal(err)
	}
	eval(0, "the service is deployed from an image now")
	if msg := lastMessage(t, st); !strings.Contains(msg, "git") {
		t.Fatal(msg)
	}
}

func TestFailureAlertExpiresADayAfterTheLastFailure(t *testing.T) {
	ctx := context.Background()
	m, st, now, eval := staleSetup(t, Rule{Name: "deploys", Type: "deployment"})
	at := now
	m.now = func() time.Time { return at }
	fail := func(id string) {
		t.Helper()
		if err := st.StartDeployment(ctx, store.Deployment{ID: id, ServiceID: "svc_1", ToRev: 1, Status: store.DeployInProgress, StartedAt: at, Trigger: "manual"}); err != nil {
			t.Fatal(err)
		}
		if err := st.FinishDeployment(ctx, id, store.DeployRolledBack, "boom", at); err != nil {
			t.Fatal(err)
		}
	}
	fail("dep_1")
	eval(1, "after the failure")
	at = now.Add(23 * time.Hour)
	eval(1, "within the day")
	fail("dep_2")
	at = now.Add(25 * time.Hour)
	eval(1, "a day after the first failure, not the last")
	at = now.Add(48 * time.Hour)
	eval(0, "a day after the last failure")
	if msg := lastMessage(t, st); !strings.Contains(msg, "no new failure") {
		t.Fatal(msg)
	}
}
