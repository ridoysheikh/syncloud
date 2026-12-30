package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/agent/docker"
)

func TestPlanAddressesSwap(t *testing.T) {
	got := planAddresses(map[string]string{"a": "10.91.2.5", "b": "10.91.2.6"},
		[]containerAddr{{TaskID: "a", ContainerID: "ca", IP: "10.91.2.6"}, {TaskID: "b", ContainerID: "cb", IP: "10.91.2.5"}})
	want := []addressMove{{"a", "ca", "10.91.2.6", "10.91.2.5"}, {"b", "cb", "10.91.2.5", "10.91.2.6"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("moves %v", got)
	}
}

func TestPlanAddressesUnchanged(t *testing.T) {
	got := planAddresses(map[string]string{"a": "10.91.2.5"},
		[]containerAddr{{TaskID: "a", ContainerID: "ca", IP: "10.91.2.5"}, {TaskID: "new", ContainerID: "cn", IP: "10.91.2.6"}})
	if len(got) != 0 {
		t.Errorf("moves %v", got)
	}
}

func TestPlanAddressesTaken(t *testing.T) {
	// "new" holds a's old address and has none saved: a keeps what it has.
	// b wants a's present address, which therefore stays taken too.
	got := planAddresses(map[string]string{"a": "10.91.2.5", "b": "10.91.2.7"},
		[]containerAddr{
			{TaskID: "new", ContainerID: "cn", IP: "10.91.2.5"},
			{TaskID: "a", ContainerID: "ca", IP: "10.91.2.7"},
			{TaskID: "b", ContainerID: "cb", IP: "10.91.2.8"},
		})
	if len(got) != 0 {
		t.Errorf("moves %v", got)
	}
}

type fakeContainer struct {
	labels  map[string]string
	ip      string
	running bool
}

// addressEngine is a Docker Engine with the given containers; it records the
// calls that change something.
func addressEngine(t *testing.T, containers map[string]fakeContainer, refuseIP string) (*docker.Client, *[]string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	calls := &[]string{}
	network := func(ip string) map[string]any {
		return map[string]any{"syncloud": map[string]any{"IPAddress": ip, "Aliases": []string{"alias"}}}
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path[strings.Index(r.URL.Path[1:], "/")+1:]
		var body struct {
			Container      string
			EndpointConfig struct {
				IPAMConfig *struct{ IPv4Address string }
			}
		}
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		switch {
		case path == "/containers/json":
			var out []map[string]any
			for id, c := range containers {
				state, ip := "exited", ""
				if c.running {
					state, ip = "running", c.ip
				}
				out = append(out, map[string]any{"Id": id, "State": state, "Labels": c.labels, "NetworkSettings": map[string]any{"Networks": network(ip)}})
			}
			_ = json.NewEncoder(w).Encode(out)
		case strings.HasSuffix(path, "/json"):
			_ = json.NewEncoder(w).Encode(map[string]any{"NetworkSettings": map[string]any{"Networks": network("")}})
		case strings.HasSuffix(path, "/disconnect"):
			*calls = append(*calls, "disconnect "+body.Container)
		case strings.HasSuffix(path, "/connect"):
			ip := ""
			if body.EndpointConfig.IPAMConfig != nil {
				ip = body.EndpointConfig.IPAMConfig.IPv4Address
			}
			*calls = append(*calls, "connect "+body.Container+" "+ip)
			if ip != "" && ip == refuseIP {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"Address already in use"}`))
			}
		case strings.HasSuffix(path, "/start"):
			*calls = append(*calls, "start "+strings.Split(path, "/")[2])
			w.WriteHeader(http.StatusNoContent)
		}
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return docker.New(ln.Addr().String()), calls
}

func managed(task string, extra ...string) map[string]string {
	l := map[string]string{LabelManaged: "true", LabelTaskID: task}
	for i := 0; i+1 < len(extra); i += 2 {
		l[extra[i]] = extra[i+1]
	}
	return l
}

var quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// After a reboot: service containers have no restart policy, so the agent
// starts those that were running, each at its old address.
func TestRestoreStartsStoppedServiceTasks(t *testing.T) {
	d, calls := addressEngine(t, map[string]fakeContainer{
		"web":     {labels: managed("t_web", "syncloud.service_id", "svc_1")},
		"job":     {labels: managed("t_job", "syncloud.service_id", "svc_1", "syncloud.job_run", "run_1")},
		"backup":  {labels: managed("t_bak", "syncloud.service_id", "db_1", "syncloud.db_member", "backup")},
		"unsaved": {labels: managed("t_new", "syncloud.service_id", "svc_1")},
	}, "")
	saved := map[string]string{"t_web": "10.91.2.5", "t_job": "10.91.2.6", "t_bak": "10.91.2.7"}
	restoreContainers(context.Background(), d, saved, true, quietLog)
	want := []string{"disconnect web", "connect web 10.91.2.5", "start web"}
	if !slices.Equal(*calls, want) {
		t.Errorf("calls %q, want %q", *calls, want)
	}
}

// Later runs only put addresses right: starting a container that exits on its
// own would start it again for ever.
func TestRestoreLaterRunsStartNothing(t *testing.T) {
	d, calls := addressEngine(t, map[string]fakeContainer{
		"web": {labels: managed("t_web", "syncloud.service_id", "svc_1")},
		"db":  {labels: managed("t_db", "syncloud.service_id", "db_1"), running: true, ip: "10.91.2.9"},
	}, "")
	restoreContainers(context.Background(), d, map[string]string{"t_web": "10.91.2.5", "t_db": "10.91.2.6"}, false, quietLog)
	want := []string{"disconnect db", "connect db 10.91.2.6"}
	if !slices.Equal(*calls, want) {
		t.Errorf("calls %q, want %q", *calls, want)
	}
}

// A refused address must not leave the container off the network.
func TestRestoreReconnectsWhenTheAddressIsRefused(t *testing.T) {
	d, calls := addressEngine(t, map[string]fakeContainer{
		"db": {labels: managed("t_db", "syncloud.service_id", "db_1"), running: true, ip: "10.91.2.9"},
	}, "10.91.2.6")
	restoreContainers(context.Background(), d, map[string]string{"t_db": "10.91.2.6"}, false, quietLog)
	want := []string{"disconnect db", "connect db 10.91.2.6", "connect db "}
	if !slices.Equal(*calls, want) {
		t.Errorf("calls %q, want %q", *calls, want)
	}
}
