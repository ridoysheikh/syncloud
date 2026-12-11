package metrics

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// The dashboard shows this error as it is: it must not carry the whole query.
func TestUnreachableStorageErrorLeavesTheQueryOut(t *testing.T) {
	s := New("http://127.0.0.1:1", slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, err := s.Query(context.Background(), Scope{ServiceID: "svc_1"}, time.Hour, time.Now())
	if err == nil || !strings.HasPrefix(err.Error(), "metrics storage unreachable") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "query") || len(err.Error()) > 120 {
		t.Fatalf("too much detail: %v", err)
	}
}
