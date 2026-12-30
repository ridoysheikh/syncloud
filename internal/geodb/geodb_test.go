package geodb

import (
	"compress/gzip"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/geodns"
)

const sample = `0.0.0.0,0.255.255.255,ZZ,ZZ,,,0,0
1.0.0.0,1.0.0.255,AS,BD,"Dhaka Division",Dhaka,23.8103,90.4125
1.0.1.0,1.0.1.255,SA,BR,"São Paulo","São Paulo",-23.5505,-46.6333
2001:db8::,2001:db8:ffff:ffff:ffff:ffff:ffff:ffff,EU,DE,Hesse,"Frankfurt am Main",50.1109,8.68213
`

func TestMonthlyDownload(t *testing.T) {
	files := map[string]string{"/dbip-city-lite-2026-11.csv.gz": sample} // this month's is not out yet
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		gz := gzip.NewWriter(w)
		_, _ = io.WriteString(gz, body)
		_ = gz.Close()
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	db := &DB{Dir: t.TempDir(), BaseURL: srv.URL, Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return now }}
	if raw, version := db.Table(); raw != nil || version != "" {
		t.Fatal("a table before any download")
	}
	ctx := context.Background()
	if err := db.Update(ctx); err != nil {
		t.Fatal(err)
	}
	raw, version := db.Table()
	if version != "2026-11" {
		t.Fatalf("version %q", version)
	}
	table, err := geodns.ParseTable(raw)
	if err != nil {
		t.Fatal(err)
	}
	if at, ok := table.Locate(netip.MustParseAddr("1.0.0.9")); !ok || at != (geodns.Location{Lat: 24, Lon: 90}) {
		t.Errorf("Dhaka: %v %v", at, ok)
	}
	if at, ok := table.Locate(netip.MustParseAddr("2001:db8::9")); !ok || at.Lat != 50 {
		t.Errorf("IPv6: %v %v", at, ok)
	}
	if at, ok := table.Locate(netip.MustParseAddr("0.1.2.3")); ok {
		t.Errorf("unallocated space must be unknown: %v", at)
	}

	// A failed or broken download keeps the old table, also after a restart.
	now = now.AddDate(0, 1, 0)
	files = map[string]string{"/dbip-city-lite-2027-01.csv.gz": "not,a,table\n"}
	if err := db.Update(ctx); err == nil {
		t.Fatal("a broken file was accepted")
	}
	files = map[string]string{}
	if err := db.Update(ctx); err == nil {
		t.Fatal("no file, and no error")
	}
	again := &DB{Dir: db.Dir}
	if got, version := again.Table(); version != "2026-11" || len(got) != len(raw) {
		t.Fatalf("the old table is gone: %q %d bytes", version, len(got))
	}
}
