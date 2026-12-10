package dbs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
)

// viewFor is how long the dashboard's view of an archive is reused. A
// finished backup clears it; restores and safety checks never use it.
const viewFor = time.Minute

// archiveCache remembers what was read of each archive, so reading it again
// downloads only new backup records and lists only newer WAL: providers
// charge per request, and an archive holds tens of thousands of segments.
type archiveCache struct {
	mu       sync.Mutex
	archives map[string]archiveRead
}

type archiveRead struct {
	at        time.Time // when it was listed; zero once a backup finished
	backups   []PgBaseBackup
	sentinels map[string]cachedSentinel // by object key
	walKey    string                    // the newest segment seen
	walAt     *time.Time
}

type cachedSentinel struct {
	etag   string
	backup PgBaseBackup
}

func (c *archiveCache) get(key string) archiveRead {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.archives[key]
}

func (c *archiveCache) put(key string, r archiveRead) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.archives == nil {
		c.archives = map[string]archiveRead{}
	}
	c.archives[key] = r
}

// expire makes the next view list every archive again.
func (c *archiveCache) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, r := range c.archives {
		r.at = time.Time{}
		c.archives[k] = r
	}
}

func archiveKey(endpoint, bucket, prefix string) string {
	return endpoint + "\x00" + bucket + "\x00" + strings.Trim(prefix, "/")
}

// viewBackups is listBackups for the dashboard, which asks every few seconds.
func (m *Manager) viewBackups(ctx context.Context, endpoint, bucket, prefix string) ([]PgBaseBackup, *time.Time, error) {
	if r := m.archives.get(archiveKey(endpoint, bucket, prefix)); !r.at.IsZero() && m.now().Sub(r.at) < viewFor {
		return r.backups, r.walAt, nil
	}
	return m.listBackups(ctx, endpoint, bucket, prefix)
}

// listBackups reads the base backups in an archive from S3, and when its
// newest WAL segment was written.
func (m *Manager) listBackups(ctx context.Context, endpoint, bucket, prefix string) ([]PgBaseBackup, *time.Time, error) {
	if m.S3 == nil {
		return nil, nil, errors.New("S3 endpoints are not available")
	}
	a, err := m.S3(ctx, endpoint)
	if err != nil {
		return nil, nil, err
	}
	cl, err := s3Client(a)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	key := archiveKey(endpoint, bucket, prefix)
	last := m.archives.get(key)
	next := archiveRead{sentinels: map[string]cachedSentinel{}}
	var out []PgBaseBackup
	base := strings.Trim(prefix, "/") + "/basebackups_005/"
	for o := range cl.ListObjects(ctx, bucket, minio.ListObjectsOptions{Prefix: base}) {
		if o.Err != nil {
			return nil, nil, o.Err
		}
		name, ok := strings.CutSuffix(strings.TrimPrefix(o.Key, base), "_backup_stop_sentinel.json")
		if !ok || strings.Contains(name, "/") {
			continue
		}
		c, ok := last.sentinels[o.Key]
		if !ok || c.etag != o.ETag {
			obj, err := cl.GetObject(ctx, bucket, o.Key, minio.GetObjectOptions{})
			if err != nil {
				return nil, nil, err
			}
			raw, err := io.ReadAll(io.LimitReader(obj, 1<<20))
			obj.Close()
			if err != nil {
				return nil, nil, err
			}
			var s sentinel
			if err := json.Unmarshal(raw, &s); err != nil {
				continue
			}
			c = cachedSentinel{etag: o.ETag, backup: PgBaseBackup{Name: name, StartTime: s.StartTime.UTC(), FinishTime: s.FinishTime.UTC(), StartLSN: lsn(s.LSN), FinishLSN: lsn(s.FinishLSN),
				CompressedSize: s.CompressedSize, UncompressedSize: s.UncompressedSize, Permanent: s.IsPermanent, PgVersion: s.PgVersion}}
		}
		next.sentinels[o.Key] = c
		out = append(out, c.backup)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FinishTime.After(out[j].FinishTime) })
	next.backups = out
	// The newest WAL segment: names sort by timeline and position, so the
	// last key listed is the newest, and only keys after it can be newer.
	// An archive without a base backup may have been emptied: read it all.
	if len(out) > 0 {
		next.walKey, next.walAt = last.walKey, last.walAt
	}
	walPrefix := strings.Trim(prefix, "/") + "/wal_005/"
	complete := true
	for o := range cl.ListObjects(ctx, bucket, minio.ListObjectsOptions{Prefix: walPrefix, StartAfter: next.walKey}) {
		if o.Err != nil {
			complete = false
			break
		}
		if o.Key > next.walKey && !strings.Contains(o.Key, ".history") && !strings.Contains(o.Key, ".partial") {
			next.walKey = o.Key
			t := o.LastModified.UTC()
			next.walAt = &t
		}
	}
	if complete {
		next.at = m.now()
	}
	m.archives.put(key, next)
	return next.backups, next.walAt, nil
}
