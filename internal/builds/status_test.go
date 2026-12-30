package builds

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/gitprovider"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// statusProvider records the commit statuses it is sent.
type statusProvider struct {
	gitprovider.Provider
	sent []gitprovider.Status
}

// statusConnections resolves every connection to one provider.
type statusConnections struct{ p gitprovider.Provider }

func (c statusConnections) Provider(context.Context, string) (store.GitConnection, gitprovider.Provider, error) {
	return store.GitConnection{}, c.p, nil
}

func (p *statusProvider) SetStatus(_ context.Context, _, _ string, s gitprovider.Status) error {
	p.sent = append(p.sent, s)
	return nil
}

// The status name is what branch protection rules on the Git host refer to.
func TestCommitStatusName(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC().Truncate(time.Second)
	env := store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}
	if err := st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", CreatedAt: now}, env); err != nil {
		t.Fatal(err)
	}
	sv := store.Service{ID: "svc_1", EnvironmentID: env.ID, Name: "web", DesiredCount: 1, CreatedAt: now}
	if err := st.CreateService(ctx, sv, `{"image":"x"}`, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateGitConnection(ctx, store.GitConnection{ID: "gcn_1", Name: "forge", Kind: gitprovider.KindGitea, SecretsEnc: []byte("x"), CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutGitSource(ctx, store.GitSource{ID: "git_1", ServiceID: sv.ID, ConnectionID: "gcn_1", Repo: "acme/web", Branch: "main", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	prov := &statusProvider{}
	m := &Manager{st: st, Connections: statusConnections{prov}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	m.sendStatus(statusReport{store.Build{ServiceID: sv.ID, SHA: "abc"}, gitprovider.StateSuccess, "Built and deployed"})

	if len(prov.sent) != 1 || prov.sent[0].Context != "syncloud/shop/production/web" {
		t.Fatalf("statuses sent %+v", prov.sent)
	}
}
