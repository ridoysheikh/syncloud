package dbs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/minio/minio-go/v7"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// Archive generations (Phase 29c). A database rebuilt from its archive after
// the cluster was lost writes to a new generation, a folder inside its
// prefix (g2, g3, …), so the archive it was rebuilt from is never written
// again. The first generation is the prefix itself.

// rebuildRecord is the database's rebuild column.
type rebuildRecord struct {
	// Gen is the generation the database archives to (0 and 1: the prefix
	// itself).
	Gen     int           `json:"gen,omitempty"`
	Rebuild *RebuildState `json:"rebuild,omitempty"`
}

func parseRebuild(raw string) rebuildRecord {
	var r rebuildRecord
	_ = json.Unmarshal([]byte(raw), &r)
	return r
}

// archivePrefix is where generation gen of the archive at base lives.
func archivePrefix(base string, gen int) string {
	if gen <= 1 {
		return base
	}
	return base + "/g" + strconv.Itoa(gen)
}

// liveArchive is the prefix a database archives to now.
func liveArchive(d store.Database, b *PgBackupSpec) string {
	return archivePrefix(backupPrefix(d, b), parseRebuild(d.Rebuild).Gen)
}

// generations lists the generations an archive holds anything in, oldest
// first, and the newest with a finished base backup (0: none).
func (m *Manager) generations(ctx context.Context, endpoint, bucket, base string) (all []int, newestWithBackup int, err error) {
	if m.S3 == nil {
		return nil, 0, errors.New("S3 endpoints are not available")
	}
	a, err := m.S3(ctx, endpoint)
	if err != nil {
		return nil, 0, err
	}
	cl, err := s3Client(a)
	if err != nil {
		return nil, 0, err
	}
	root := strings.Trim(base, "/") + "/"
	for o := range cl.ListObjects(ctx, bucket, minio.ListObjectsOptions{Prefix: root}) {
		if o.Err != nil {
			return nil, 0, o.Err
		}
		switch name := strings.TrimSuffix(strings.TrimPrefix(o.Key, root), "/"); {
		case name == "basebackups_005" || name == "wal_005":
			all = append(all, 1)
		case strings.HasPrefix(name, "g"):
			if n, err := strconv.Atoi(name[1:]); err == nil && n > 1 {
				all = append(all, n)
			}
		}
	}
	slices.Sort(all)
	all = slices.Compact(all)
	for _, g := range slices.Backward(all) {
		backups, _, err := m.listBackups(ctx, endpoint, bucket, archivePrefix(strings.Trim(base, "/"), g))
		if err != nil {
			return nil, 0, err
		}
		if len(backups) > 0 {
			return all, g, nil
		}
	}
	return all, 0, nil
}
