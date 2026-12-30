package metrics

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Everything written to the local store goes to the standby's too.
func TestWritesAreCopied(t *testing.T) {
	got := make(chan string, 10)
	record := func(who string) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if r.Method == http.MethodPost {
				got <- who + " " + strings.TrimSpace(string(b))
			} else {
				io.WriteString(w, `traefik_service_requests_total{service="syncloud-controller@http"} 1`)
			}
		}))
		t.Cleanup(s.Close)
		return s
	}
	local, standby := record("local"), record("standby")
	s := New(local.URL, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.Copy().Second = func() (*http.Client, string, string, bool) { return http.DefaultClient, standby.URL, "s1", true }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.Copy().Run(ctx)

	expect := func(what, line string) {
		t.Helper()
		seen := map[string]bool{}
		for range 2 {
			select {
			case v := <-got:
				seen[v] = true
			case <-time.After(10 * time.Second):
			}
		}
		if !seen["local "+line] || !seen["standby "+line] {
			t.Errorf("%s: %v", what, seen)
		}
	}
	if err := s.Import(ctx, "a 1\n"); err != nil {
		t.Fatal(err)
	}
	expect("import", "a 1")
	if err := s.ScrapeTraefikOnce(ctx, standby.URL+"/metrics", "ctl-0", func(context.Context) map[string]ServiceName { return nil }); err != nil {
		t.Fatal(err)
	}
	expect("scrape", `traefik_service_requests_total{project="syncloud",environment="system",app="controller",service="syncloud-controller@http"} 1`)
	go s.Run(ctx)
	s.in <- sample{raw: "b 2\n"}
	expect("samples", "b 2")
}
