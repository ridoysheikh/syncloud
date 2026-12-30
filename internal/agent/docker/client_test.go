package docker

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// fakeEngine serves h on a unix socket and returns a client for it.
func fakeEngine(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "sc") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return New(ln.Addr().String())
}

func TestNetworkConnectSendsAddressAndAliases(t *testing.T) {
	var path string
	var body map[string]any
	c := fakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
	})
	if err := c.NetworkConnect(context.Background(), "syncloud", "abc", "10.91.2.5", []string{"etcd-a1"}); err != nil {
		t.Fatal(err)
	}
	if path != "POST /"+APIVersion+"/networks/syncloud/connect" {
		t.Errorf("request %q", path)
	}
	got, _ := json.Marshal(body)
	want := `{"Container":"abc","EndpointConfig":{"Aliases":["etcd-a1"],"IPAMConfig":{"IPv4Address":"10.91.2.5"}}}`
	if string(got) != want {
		t.Errorf("body %s, want %s", got, want)
	}
}
