package logs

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

// Log lines go to the standby's store as they go to the local one.
func TestLinesAreCopied(t *testing.T) {
	got := make(chan string, 4)
	record := func(who string) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			got <- who + " " + r.URL.Path + " " + r.Header.Get("Content-Type") + " " + strings.TrimSpace(string(b))
		}))
		t.Cleanup(s.Close)
		return s
	}
	local, standby := record("local"), record("standby")
	s := New(nil, local.URL, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.Copy().Second = func() (*http.Client, string, string, bool) { return http.DefaultClient, standby.URL, "s1", true }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.Copy().Run(ctx)
	if err := s.write(ctx, []Line{{Message: "hello", Project: "shop"}}); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for range 2 {
		select {
		case v := <-got:
			who, rest, _ := strings.Cut(v, " ")
			lines = append(lines, rest)
			if !strings.HasPrefix(rest, "/insert/jsonline application/stream+json {") || !strings.Contains(rest, `"_msg":"hello"`) {
				t.Errorf("%s got %q", who, rest)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a store got nothing")
		}
	}
	if lines[0] != lines[1] {
		t.Errorf("the copies differ: %v", lines)
	}
}
