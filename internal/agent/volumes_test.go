package agent

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/agent/docker"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// fakeEngine is a Docker Engine on a socket of its own that answers h.
func fakeEngine(t *testing.T, h http.HandlerFunc) *docker.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "dk") // socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return docker.New(sock)
}

// The node says which database and etcd volumes it holds, so a recovery
// knows where data survived; one that cannot list them says so.
func TestHelloReportsDataVolumes(t *testing.T) {
	fail := false
	d := fakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if fail || !strings.HasSuffix(r.URL.Path, "/volumes") {
			http.Error(w, `{"message":"no"}`, http.StatusInternalServerError)
			return
		}
		io.WriteString(w, `{"Volumes":[{"Name":"syncloud-registry"},{"Name":"syncloud-etcd-e0"},{"Name":"other"},{"Name":"syncloud-db-db_x-m0"}]}`)
	})
	r := NewRunner(d, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := &agentv1.Hello{}
	r.addVolumes(context.Background(), h)
	if !h.GetReportsVolumes() || !slices.Equal(h.GetVolumes(), []string{"syncloud-db-db_x-m0", "syncloud-etcd-e0"}) {
		t.Errorf("reported %v %v", h.GetReportsVolumes(), h.GetVolumes())
	}
	fail = true
	h = &agentv1.Hello{}
	r.addVolumes(context.Background(), h)
	if h.GetReportsVolumes() || len(h.GetVolumes()) != 0 {
		t.Errorf("after a failure: %v %v", h.GetReportsVolumes(), h.GetVolumes())
	}
}
