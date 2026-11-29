package docker

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestLoadImage(t *testing.T) {
	answer := `{"stream":"Loaded image: pg:1\n"}`
	got := ""
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || strings.TrimPrefix(r.URL.Path, "/"+APIVersion) != "/images/load" || r.Header.Get("Content-Type") != "application/x-tar" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		io.WriteString(w, answer)
	})
	if err := c.LoadImage(context.Background(), strings.NewReader("a tar")); err != nil || got != "a tar" {
		t.Fatalf("%v, sent %q", err, got)
	}
	// Docker reports a bad archive in the answer, not in the status.
	answer = `{"stream":"…"}` + "\n" + `{"errorDetail":{"message":"unexpected EOF"},"error":"unexpected EOF"}`
	if err := c.LoadImage(context.Background(), strings.NewReader("a tar")); err == nil || !strings.Contains(err.Error(), "unexpected EOF") {
		t.Errorf("a failed load: %v", err)
	}
}
