package dbs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// A dashboard left on the Backups tab must not download every backup's
// record and list the whole WAL archive on each refresh.
func TestArchiveReadsAreIncremental(t *testing.T) {
	ctx := context.Background()
	m := &Manager{now: time.Now}
	s := fakeArchive(t, m)
	var mu sync.Mutex
	var gets, lists int
	var after []string
	count := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		switch q := r.URL.Query(); {
		case q.Has("list-type"):
			lists++
			if strings.HasSuffix(q.Get("prefix"), "wal_005/") {
				after = append(after, q.Get("start-after"))
			}
		case r.Method == http.MethodGet && !q.Has("location"):
			gets++
		}
		mu.Unlock()
		s.ServeHTTP(w, r)
	}))
	defer count.Close()
	m.S3 = func(context.Context, string) (S3Access, error) {
		return S3Access{URL: count.URL, AccessKeyID: "k", SecretAccessKey: "s", PathStyle: true}, nil
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	putBackup(s, "a", "base_1", at)
	s.Put("pg-backups", "a/wal_005/000000010000000000000001.zst", []byte("x"), at.Add(time.Minute))
	read := func() ([]PgBaseBackup, *time.Time) {
		t.Helper()
		mu.Lock()
		gets, lists, after = 0, 0, nil
		mu.Unlock()
		b, w, err := m.listBackups(ctx, "e", "pg-backups", "a")
		if err != nil {
			t.Fatal(err)
		}
		return b, w
	}
	read()
	if gets != 1 {
		t.Fatalf("first read: %d downloads", gets)
	}
	b, w := read()
	if gets != 0 || lists != 2 || len(after) != 1 || after[0] != "a/wal_005/000000010000000000000001.zst" {
		t.Fatalf("second read: %d downloads, %d lists, from %q", gets, lists, after)
	}
	if len(b) != 1 || w == nil || !w.Equal(at.Add(time.Minute)) {
		t.Fatalf("nothing new: %+v %v", b, w)
	}
	putBackup(s, "a", "base_2", at.Add(time.Hour))
	s.Put("pg-backups", "a/wal_005/000000010000000000000002.zst", []byte("x"), at.Add(2*time.Hour))
	b, w = read()
	if gets != 1 || len(b) != 2 || b[0].Name != "base_2" || !w.Equal(at.Add(2*time.Hour)) {
		t.Fatalf("after a new backup: %d downloads, %+v %v", gets, b, w)
	}
}
