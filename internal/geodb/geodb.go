// Package geodb keeps the table the name servers locate visitors with
// (Phase 30e): DB-IP's free city database, reduced to network → rounded
// coordinates. The leader fetches it once a month.
//
// IP geolocation by DB-IP (https://db-ip.com), CC BY 4.0: the dashboard
// shows the credit.
package geodb

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/geodns"
)

// DefaultURL is where DB-IP publishes the monthly files.
const DefaultURL = "https://download.db-ip.com/free"

const (
	fileName   = "table.bin"
	checkEvery = 6 * time.Hour
)

// DB is the table on disk.
type DB struct {
	Dir     string
	BaseURL string
	Log     *slog.Logger
	Now     func() time.Time

	mu      sync.Mutex
	loaded  bool
	raw     []byte
	version string
}

func (d *DB) path() string { return filepath.Join(d.Dir, fileName) }

// Table is the packed table (geodns.ParseTable) and the month it is from;
// nil before the first download. The file is "<YYYY-MM>\n<table>".
func (d *DB) Table() ([]byte, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.loaded {
		d.loaded = true
		b, err := os.ReadFile(d.path())
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) && d.Log != nil {
				d.Log.Warn("location table", "err", err)
			}
			return nil, ""
		}
		if version, raw, ok := bytes.Cut(b, []byte("\n")); ok {
			d.raw, d.version = raw, string(version)
		}
	}
	return d.raw, d.version
}

// Update fetches this month's file, or last month's while this one is not out.
func (d *DB) Update(ctx context.Context) error {
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	base := d.BaseURL
	if base == "" {
		base = DefaultURL
	}
	first := time.Date(now().UTC().Year(), now().UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	var errs []error
	for _, month := range []time.Time{first, first.AddDate(0, -1, 0)} {
		version := month.Format("2006-01")
		if _, have := d.Table(); have == version {
			return nil
		}
		table, err := fetch(ctx, strings.TrimSuffix(base, "/")+"/dbip-city-lite-"+version+".csv.gz")
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", version, err))
			continue
		}
		return d.save(version, table.Marshal())
	}
	return fmt.Errorf("download the location database: %w", errors.Join(errs...))
}

func fetch(ctx context.Context, url string) (*geodns.Table, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "syncloud")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errors.New(res.Status)
	}
	gz, err := gzip.NewReader(res.Body)
	if err != nil {
		return nil, err
	}
	return Reduce(gz)
}

// Reduce turns DB-IP's CSV (first address, last address, continent, country,
// region, city, latitude, longitude) into a table.
func Reduce(r io.Reader) (*geodns.Table, error) {
	rows := csv.NewReader(r)
	rows.ReuseRecord = true
	rows.FieldsPerRecord = 8
	var b geodns.Builder
	n := 0
	for {
		row, err := rows.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		from, err1 := netip.ParseAddr(row[0])
		to, err2 := netip.ParseAddr(row[1])
		lat, err3 := strconv.ParseFloat(row[6], 64)
		lon, err4 := strconv.ParseFloat(row[7], 64)
		if err := errors.Join(err1, err2, err3, err4); err != nil {
			return nil, fmt.Errorf("line %d: %w", n+1, err)
		}
		at := geodns.Location{Lat: lat, Lon: lon}
		if lat == 0 && lon == 0 { // "nowhere": unallocated and private space
			at = geodns.Location{Lat: math.NaN()}
		}
		if err := b.Add(from, to, at); err != nil {
			return nil, fmt.Errorf("line %d: %w", n+1, err)
		}
		n++
	}
	if n == 0 {
		return nil, errors.New("the file is empty")
	}
	return b.Table(), nil
}

func (d *DB) save(version string, raw []byte) error {
	if err := os.MkdirAll(d.Dir, 0o700); err != nil {
		return err
	}
	tmp := d.path() + ".tmp"
	if err := os.WriteFile(tmp, append([]byte(version+"\n"), raw...), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, d.path()); err != nil {
		return err
	}
	d.mu.Lock()
	d.loaded, d.raw, d.version = true, raw, version
	d.mu.Unlock()
	return nil
}

// Run keeps the table current while wanted says there is a delegated
// subdomain: without one, nothing is fetched from outside.
func (d *DB) Run(ctx context.Context, wanted func(context.Context) bool, updated func()) {
	t := time.NewTicker(checkEvery)
	defer t.Stop()
	for {
		if wanted(ctx) {
			_, before := d.Table()
			if err := d.Update(ctx); err != nil && ctx.Err() == nil {
				d.Log.Warn("location table: keeping the one there is", "err", err)
			}
			if _, after := d.Table(); after != before && updated != nil {
				updated()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
