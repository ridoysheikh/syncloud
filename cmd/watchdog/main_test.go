package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --test, what the installer runs, reaches the channel; the configuration
// comes from a file, the systemd credential or the environment.
func TestTestMessageReachesTheChannel(t *testing.T) {
	var got []string
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, string(b))
	}))
	defer hook.Close()
	conf := `{"targets":[{"name":"prod","url":"` + hook.URL + `"}],"channels":[{"type":"webhook","url":"` + hook.URL + `"}]}`
	dir := t.TempDir()
	file := filepath.Join(dir, "config")
	if err := os.WriteFile(file, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	if err := run([]string{"--config", file, "--test"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	if err := run([]string{"--test"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	t.Setenv("SYNCLOUD_WATCHDOG_CONFIG", conf)
	if err := run([]string{"--test"}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !strings.Contains(got[0], `"status":"test"`) || !strings.Contains(got[0], "prod") {
		t.Fatalf("%d messages: %v", len(got), got)
	}
}
