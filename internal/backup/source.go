package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"

	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// What a recovery needs to find a backup in a storage and to start from it
// (Phase 29c).

// ErrWrongRecoveryKey means the recovery key does not open a backup.
var ErrWrongRecoveryKey = errors.New("the recovery key does not open the backup")

// Inspect opens a bundle with the recovery key and returns the master key it
// holds and what made it (empty for bundles from before that was recorded).
func Inspect(bundle []byte, recoveryKey string) (master []byte, meta Meta, err error) {
	wrapped, sealed, err := split(bundle)
	if err != nil {
		return nil, meta, err
	}
	if master, err = secrets.Unwrap(wrapped, recoveryKey); err != nil {
		return nil, meta, fmt.Errorf("%w: %v", ErrWrongRecoveryKey, err)
	}
	box, err := secrets.New(master)
	if err != nil {
		return nil, meta, err
	}
	tgz, err := box.Open(sealed, []byte(aad))
	if err != nil {
		return nil, meta, fmt.Errorf("the backup is damaged: %w", err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, meta, fmt.Errorf("the backup is damaged: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return master, meta, nil
		} else if err != nil {
			return nil, meta, fmt.Errorf("the backup is damaged: %w", err)
		}
		if h.Name == MetaFile {
			if err := json.NewDecoder(io.LimitReader(tr, h.Size)).Decode(&meta); err != nil {
				return nil, meta, fmt.Errorf("the backup is damaged: %w", err)
			}
			return master, meta, nil
		}
	}
}

// folderDepth and folderLimit bound the search for backups in a bucket.
const (
	folderDepth = 8
	folderLimit = 1000
)

// Folders lists the controller backups in a bucket by folder, newest first
// in each: those of cfg.Prefix when it is set, else of every folder. The
// folders SynCloud keeps other data in are not searched.
func Folders(ctx context.Context, cfg Config) (map[string][]Object, error) {
	cl, err := s3Client(cfg)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	out := map[string][]Object{}
	queue := []string{strings.Trim(cfg.Prefix, "/")}
	for seen := 0; len(queue) > 0 && seen < folderLimit; seen++ {
		dir := queue[0]
		queue = queue[1:]
		prefix := ""
		if dir != "" {
			prefix = dir + "/"
		}
		for o := range cl.ListObjects(ctx, cfg.Bucket, minio.ListObjectsOptions{Prefix: prefix}) {
			if o.Err != nil {
				return nil, fmt.Errorf("cannot list bucket %s: %w", cfg.Bucket, explainS3(o.Err, cfg))
			}
			name := path.Base(o.Key)
			switch {
			case strings.HasSuffix(o.Key, "/"):
				sub := strings.TrimSuffix(o.Key, "/")
				if cfg.Prefix == "" && !strings.HasPrefix(name, "syncloud-") && strings.Count(sub, "/") < folderDepth {
					queue = append(queue, sub)
				}
			case strings.HasPrefix(name, "syncloud-") && strings.HasSuffix(name, Ext):
				out[dir] = append(out[dir], Object{Name: name, Size: o.Size, CreatedAt: o.LastModified.UTC()})
			}
		}
	}
	for _, objs := range out {
		slices.SortFunc(objs, func(a, b Object) int { return strings.Compare(b.Name, a.Name) })
	}
	return out, nil
}

// Repoint makes the restored settings in st reach the storage with the
// access a person gave: the connection backups use gets that address and
// key, and the settings the folder the backup was found in. endpoint changes
// a registered connection.
func Repoint(ctx context.Context, st *store.Store, box *secrets.Box, access Config, endpoint func(ctx context.Context, id string, access Config) error) error {
	var c Config
	raw, ok, err := st.GetSetting(ctx, settingConfig)
	if err != nil {
		return err
	}
	if ok {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return fmt.Errorf("the restored backup settings: %w", err)
		}
	} else {
		c = Config{IntervalMinutes: 60, Retain: 48}
	}
	c.Bucket, c.Prefix = access.Bucket, access.Prefix
	if c.EndpointID != "" {
		if err := endpoint(ctx, c.EndpointID, access); err != nil {
			return fmt.Errorf("point the S3 connection at the storage: %w", err)
		}
	} else {
		c.Endpoint, c.AccessKeyID = access.Endpoint, access.AccessKeyID
		if access.Region != "" {
			c.Region = access.Region
		}
		c.PathStyle = c.PathStyle || access.PathStyle
		sealed := box.Seal([]byte(access.SecretAccessKey), []byte(settingSecret))
		if err := st.SetSetting(ctx, settingSecret, base64.StdEncoding.EncodeToString(sealed)); err != nil {
			return err
		}
	}
	out, _ := json.Marshal(c)
	return st.SetSetting(ctx, settingConfig, string(out))
}
