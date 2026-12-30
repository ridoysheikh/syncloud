package api

import (
	"context"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/readiness"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Somebody sees only the findings about what they may read.
func TestFindingsRespectAccess(t *testing.T) {
	finding := func(key, project, action, resource string) readiness.Finding {
		return readiness.Finding{Key: key, Severity: readiness.Outage, Title: key, Project: project, Action: action, Resource: resource}
	}
	all := []readiness.Finding{
		finding("svc-shop", "shop", "service:GetService", "srn:syncloud:project/shop/env/production/service/web"),
		finding("db-shop", "shop", "database:GetDatabase", "srn:syncloud:project/shop/env/production/database/db"),
		finding("svc-bank", "bank", "service:GetService", "srn:syncloud:project/bank/env/production/service/web"),
		finding("no-standby", "", "controller:ListControllers", "srn:syncloud:*"),
	}
	e := newEnv(t, func(o *Options) {
		o.Readiness = func(context.Context) []readiness.Finding { return all }
	})
	e.setupRoot(t)
	ctx, now := context.Background(), time.Now()
	for _, p := range []string{"shop", "bank"} {
		if err := e.st.CreateProject(ctx, store.Project{ID: "prj_" + p, Name: p, CreatedAt: now}, store.Environment{ID: "env_" + p, Name: "production", CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	keys := func(c *testEnv) []string {
		t.Helper()
		resp, out := c.do(t, "GET", "/api/v1/readiness", nil, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("readiness: %d %v", resp.StatusCode, out)
		}
		var got []string
		for _, f := range out["findings"].([]any) {
			got = append(got, f.(map[string]any)["key"].(string))
		}
		return got
	}
	if got := keys(e); !slices.Equal(got, []string{"svc-shop", "db-shop", "svc-bank", "no-standby"}) {
		t.Errorf("root sees %v", got)
	}
	_, ann := e.do(t, "POST", "/api/v1/iam/users", map[string]string{"email": "ann@example.com", "name": "Ann", "password": pw}, nil)
	if resp, body := e.do(t, "POST", "/api/v1/iam/attachments", map[string]string{"principalType": "user", "principalId": ann["id"].(string), "policy": "Developer:shop"}, nil); resp.StatusCode != 200 {
		t.Fatalf("attach: %d %v", resp.StatusCode, body)
	}
	a := e.as(t)
	a.do(t, "POST", "/api/v1/auth/login", map[string]string{"email": "ann@example.com", "password": pw}, nil)
	if got := keys(a); !slices.Equal(got, []string{"svc-shop", "db-shop"}) {
		t.Errorf("a developer of shop sees %v", got)
	}
}

// A watchdog that asks counts as somebody watching.
func TestWatchdogIsNoticed(t *testing.T) {
	e := newEnv(t)
	srv := e.api
	if !srv.WatchdogSeen().IsZero() {
		t.Fatal("seen before anything asked")
	}
	e.do(t, "GET", "/api/v1/system/health", nil, map[string]string{"User-Agent": "curl/8"})
	if !srv.WatchdogSeen().IsZero() {
		t.Fatal("another client counts as the watchdog")
	}
	e.do(t, "GET", "/api/v1/system/health", nil, map[string]string{"User-Agent": "SynCloud-Watchdog"})
	if time.Since(srv.WatchdogSeen()) > time.Minute {
		t.Fatalf("not noticed: %v", srv.WatchdogSeen())
	}
}

// Accepting a risk takes more than seeing it: a project's owner or an
// administrator, and only for findings they are shown.
func TestAcceptARisk(t *testing.T) {
	all := []readiness.Finding{
		{Key: "svc:shop/web", Severity: readiness.Outage, Project: "shop", Action: "service:GetService", Resource: "srn:syncloud:project/shop/env/production/service/web"},
		{Key: "svc:bank/web", Severity: readiness.Outage, Project: "bank", Action: "service:GetService", Resource: "srn:syncloud:project/bank/env/production/service/web"},
		{Key: "no-standby", Severity: readiness.Outage, Action: "controller:ListControllers", Resource: "srn:syncloud:*"},
	}
	e := newEnv(t, func(o *Options) {
		o.Readiness = func(context.Context) []readiness.Finding { return slices.Clone(all) }
		o.Risks = readiness.NewAcceptances(o.Store)
	})
	e.setupRoot(t)
	ctx, now := context.Background(), time.Now()
	for _, p := range []string{"shop", "bank"} {
		if err := e.st.CreateProject(ctx, store.Project{ID: "prj_" + p, Name: p, CreatedAt: now}, store.Environment{ID: "env_" + p, Name: "production", CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	signIn := func(email, policy string) *testEnv {
		t.Helper()
		_, u := e.do(t, "POST", "/api/v1/iam/users", map[string]string{"email": email, "name": email, "password": pw}, nil)
		if resp, body := e.do(t, "POST", "/api/v1/iam/attachments", map[string]string{"principalType": "user", "principalId": u["id"].(string), "policy": policy}, nil); resp.StatusCode != 200 {
			t.Fatalf("attach: %d %v", resp.StatusCode, body)
		}
		c := e.as(t)
		c.do(t, "POST", "/api/v1/auth/login", map[string]string{"email": email, "password": pw}, nil)
		return c
	}
	accept := func(c *testEnv, key string) int {
		t.Helper()
		resp, _ := c.do(t, "PUT", "/api/v1/readiness/accepted", map[string]string{"key": key}, nil)
		return resp.StatusCode
	}
	stop := func(c *testEnv, key string) int {
		t.Helper()
		resp, _ := c.do(t, "DELETE", "/api/v1/readiness/accepted?key="+url.QueryEscape(key), nil, nil)
		return resp.StatusCode
	}
	accepted := func() (got []string) {
		t.Helper()
		_, out := e.do(t, "GET", "/api/v1/readiness", nil, nil)
		for _, f := range out["findings"].([]any) {
			if m := f.(map[string]any); m["accepted"] == true {
				got = append(got, m["key"].(string))
			}
		}
		return got
	}
	dev := signIn("dev@example.com", "Developer:shop")
	owner := signIn("owner@example.com", "ProjectOwner:shop")
	if got := accept(dev, "svc:shop/web"); got != 403 {
		t.Errorf("a developer accepted a risk: %d", got)
	}
	if got := accept(owner, "svc:bank/web"); got != 404 {
		t.Errorf("an owner of shop accepted bank's risk: %d", got)
	}
	if got := accept(owner, "no-standby"); got != 404 {
		t.Errorf("an owner of shop accepted the platform's risk: %d", got)
	}
	if got := accept(e, "gone"); got != 404 {
		t.Errorf("accepted a finding there is not: %d", got)
	}
	if got := accepted(); got != nil {
		t.Fatalf("accepted by refusals: %v", got)
	}
	if got := accept(owner, "svc:shop/web"); got != 204 {
		t.Fatalf("owner: %d", got)
	}
	if got := accept(e, "no-standby"); got != 204 {
		t.Fatalf("root: %d", got)
	}
	if got := accepted(); !slices.Equal(got, []string{"svc:shop/web", "no-standby"}) {
		t.Errorf("accepted: %v", got)
	}
	if got := stop(dev, "svc:shop/web"); got != 403 {
		t.Errorf("a developer stopped accepting: %d", got)
	}
	if got := stop(owner, "no-standby"); got != 404 {
		t.Errorf("an owner of shop undid the platform's: %d", got)
	}
	if got := stop(owner, "svc:shop/web"); got != 204 {
		t.Errorf("owner stops: %d", got)
	}
	if got := stop(e, "svc:shop/web"); got != 404 {
		t.Errorf("stopping what is not accepted: %d", got)
	}
	if got := accepted(); !slices.Equal(got, []string{"no-standby"}) {
		t.Errorf("accepted: %v", got)
	}
}
