package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Restoring a deleted database reads its data: listing the kept backups is
// not enough, it takes the right to that database's credentials.
func TestRestoreFromKeptNeedsTheDatabasesCredentials(t *testing.T) {
	box, _ := secrets.New(make([]byte, 32))
	e := newEnv(t, func(o *Options) {
		o.Databases = dbs.New(o.Store, nil, nil, nil, box, events.NewBus(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	})
	e.setupRoot(t)
	ctx := context.Background()
	for engine, id := range map[string]string{"postgres": "kept_pg", "valkey": "kept_kv"} {
		if err := e.st.AddKeptArchive(ctx, store.KeptArchive{ID: id, DatabaseID: "db_" + engine, Name: engine + "-old", Engine: engine, Version: "1",
			Project: "billing", Environment: "production", EndpointID: "s3e_1", Bucket: "b", Prefix: "p", KeyEnc: []byte("x"), DeletedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	resp, ann := e.do(t, "POST", "/api/v1/iam/users", map[string]string{"email": "ann@example.com", "name": "Ann", "password": pw}, nil)
	if resp.StatusCode != 201 {
		t.Fatalf("create user: %d %v", resp.StatusCode, ann)
	}
	doc := `{"Version":"2026-01","Statement":[{"Effect":"Allow","Action":["backup:List*","database:CreateDatabase"],"Resource":"*"}]}`
	resp, pol := e.do(t, "POST", "/api/v1/iam/policies", map[string]any{"name": "lists", "document": json.RawMessage(doc)}, nil)
	if resp.StatusCode != 201 {
		t.Fatalf("create policy: %d %v", resp.StatusCode, pol)
	}
	e.do(t, "POST", "/api/v1/iam/attachments", map[string]string{"principalType": "user", "principalId": ann["id"].(string), "policy": pol["id"].(string)}, nil)
	a := e.as(t)
	if resp, _ := a.do(t, "POST", "/api/v1/auth/login", map[string]string{"email": "ann@example.com", "password": pw}, nil); resp.StatusCode != 200 {
		t.Fatalf("login: %d", resp.StatusCode)
	}
	for name, body := range map[string]map[string]any{
		"postgres": {"name": "copy", "engine": "postgres", "restore": map[string]any{"kept": "kept_pg"}},
		"valkey":   {"name": "copy", "engine": "valkey", "snapshot": map[string]any{"kept": "kept_kv"}},
	} {
		resp, out := a.do(t, "POST", "/api/v1/databases", body, nil)
		msg, _ := json.Marshal(out)
		if resp.StatusCode != 403 || !strings.Contains(string(msg), "database:GetDatabaseCredentials") {
			t.Errorf("%s: %d %s", name, resp.StatusCode, msg)
		}
	}
}
