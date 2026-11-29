package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/recovery"
)

type fakeRecovery struct {
	state   recovery.State
	retried []string
}

func (f *fakeRecovery) View() recovery.State { return f.state }
func (f *fakeRecovery) Retry(_ context.Context, id string, to *time.Time) error {
	if id != "db_1" {
		return errors.New("nothing to try again for " + id)
	}
	if to != nil {
		id += " " + to.Format(time.RFC3339)
	}
	f.retried = append(f.retried, id)
	return nil
}

func TestRecoveryRoutes(t *testing.T) {
	f := &fakeRecovery{}
	e := newEnv(t, func(o *Options) { o.Recovery = f })
	e.setupRoot(t)
	// Never recovered.
	resp, body := e.do(t, "GET", "/api/v1/cluster-restore", nil, nil)
	if resp.StatusCode != 200 || body["recovery"] != nil {
		t.Fatalf("without a recovery: %d %v", resp.StatusCode, body)
	}
	f.state = recovery.State{ID: "rec_1", Active: true, Phase: recovery.PhaseDatabases,
		Items: []recovery.Item{{Kind: "database", ID: "db_1", Name: "orders", State: recovery.ItemFailed, Detail: "boom"}}}
	resp, body = e.do(t, "GET", "/api/v1/cluster-restore", nil, nil)
	r, _ := body["recovery"].(map[string]any)
	if resp.StatusCode != 200 || r == nil || r["phase"] != "databases" || len(r["items"].([]any)) != 1 {
		t.Fatalf("running: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", "/api/v1/cluster-restore/items/db_1/retry", map[string]any{}, nil); resp.StatusCode != 200 {
		t.Errorf("retry: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "POST", "/api/v1/cluster-restore/items/db_1/retry", map[string]any{"targetTime": "2026-11-28T10:00:00Z"}, nil); resp.StatusCode != 200 {
		t.Errorf("retry to a moment: %d %v", resp.StatusCode, body)
	}
	if len(f.retried) != 2 || f.retried[1] != "db_1 2026-11-28T10:00:00Z" {
		t.Errorf("retried %v", f.retried)
	}
	if resp, _ := e.do(t, "POST", "/api/v1/cluster-restore/items/db_9/retry", map[string]any{}, nil); resp.StatusCode != 400 {
		t.Errorf("an unknown item: %d", resp.StatusCode)
	}
	// Reading takes backup:Get*, trying again more than that.
	resp, ann := e.do(t, "POST", "/api/v1/iam/users", map[string]string{"email": "ann@example.com", "name": "Ann", "password": pw}, nil)
	if resp.StatusCode != 201 {
		t.Fatalf("create user: %d %v", resp.StatusCode, ann)
	}
	e.do(t, "POST", "/api/v1/iam/attachments", map[string]string{"principalType": "user", "principalId": ann["id"].(string), "policy": "ReadOnly"}, nil)
	a := e.as(t)
	if resp, _ := a.do(t, "POST", "/api/v1/auth/login", map[string]string{"email": "ann@example.com", "password": pw}, nil); resp.StatusCode != 200 {
		t.Fatalf("login: %d", resp.StatusCode)
	}
	if resp, _ := a.do(t, "GET", "/api/v1/cluster-restore", nil, nil); resp.StatusCode != 200 {
		t.Errorf("a reader: %d", resp.StatusCode)
	}
	if resp, _ := a.do(t, "POST", "/api/v1/cluster-restore/items/db_1/retry", map[string]any{}, nil); resp.StatusCode != 403 {
		t.Errorf("a reader retrying: %d", resp.StatusCode)
	}
}

// The move token stays on the server, sealed or not.
func TestRecoveryHidesTheMoveToken(t *testing.T) {
	f := &fakeRecovery{state: recovery.State{ID: "rec_1", Active: true, Move: &recovery.Move{From: "https://old", Token: "c2VhbGVk"}}}
	e := newEnv(t, func(o *Options) { o.Recovery = f })
	e.setupRoot(t)
	_, body := e.do(t, "GET", "/api/v1/cluster-restore", nil, nil)
	r, _ := body["recovery"].(map[string]any)
	m, _ := r["move"].(map[string]any)
	if m == nil || m["from"] != "https://old" || m["token"] != nil {
		t.Errorf("move: %v", body)
	}
	if f.state.Move.Token == "" {
		t.Error("the recovery's own state was changed")
	}
}
