package recovery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

// Source is the recovery storage as a person gives it. Prefix is only needed
// when the bucket holds more than one cluster.
type Source struct {
	URL, Region, AccessKeyID, SecretAccessKey string
	PathStyle                                 bool
	Bucket, Prefix                            string
}

func (s Source) config() backup.Config {
	return backup.Config{Endpoint: strings.TrimRight(s.URL, "/"), Region: s.Region, AccessKeyID: s.AccessKeyID,
		SecretAccessKey: s.SecretAccessKey, PathStyle: s.PathStyle, Bucket: s.Bucket, Prefix: strings.Trim(s.Prefix, "/")}
}

// Candidate is the backup a recovery would start from.
type Candidate struct {
	// Bucket and Prefix are the folder it is in (empty for a file); Object
	// its name.
	Bucket, Prefix, Object string
	File                   bool
	CreatedAt              time.Time
	Meta                   backup.Meta
	Bundle                 []byte
	// Owner is the controller that owns the folder, when it says.
	Owner *backup.Owner
}

// Where is the folder or file the backup is from.
func (c Candidate) Where() string {
	if c.File {
		return c.Object
	}
	return strings.TrimSuffix("s3://"+c.Bucket+"/"+c.Prefix, "/")
}

var (
	// ErrNoBackups: the storage holds no controller backup.
	ErrNoBackups = errors.New("no SynCloud backups found in the bucket")
	// ErrWrongKey: the key opens none of the newest backups.
	ErrWrongKey = errors.New("the recovery key does not open the newest backup in the storage")
)

// SeveralClustersError: the key opens the backups of more than one cluster.
type SeveralClustersError struct{ Prefixes []string }

func (e *SeveralClustersError) Error() string {
	return "the bucket holds more than one cluster; choose its folder with --s3-prefix: " + strings.Join(e.Prefixes, ", ")
}

// nameTime is when a backup was made, from its name.
func nameTime(name string, fallback time.Time) time.Time {
	stamp := strings.TrimSuffix(strings.TrimPrefix(name, "syncloud-"), backup.Ext)
	if t, err := time.Parse("20060102T150405Z", stamp); err == nil {
		return t
	}
	return fallback
}

// Find picks the newest backup the recovery key opens. Only the newest of
// each folder counts: an older one is never used without saying so.
func Find(ctx context.Context, src Source, recoveryKey string) (Candidate, error) {
	cfg := src.config()
	folders, err := backup.Folders(ctx, cfg)
	if err != nil {
		return Candidate{}, err
	}
	if len(folders) == 0 {
		return Candidate{}, ErrNoBackups
	}
	names := make([]string, 0, len(folders))
	for f := range folders {
		names = append(names, f)
	}
	slices.Sort(names)
	var found []Candidate
	clusters := map[string]bool{} // master keys
	for _, folder := range names {
		newest := folders[folder][0]
		fc := cfg
		fc.Prefix = folder
		bundle, _, err := backup.Download(ctx, fc, newest.Name)
		if err != nil {
			return Candidate{}, fmt.Errorf("download %s: %w", newest.Name, err)
		}
		master, meta, err := backup.Inspect(bundle, recoveryKey)
		if errors.Is(err, backup.ErrWrongRecoveryKey) {
			continue // another cluster's, or made with another key
		} else if err != nil {
			return Candidate{}, fmt.Errorf("%s/%s: %w", folder, newest.Name, err)
		}
		c := Candidate{Bucket: cfg.Bucket, Prefix: folder, Object: newest.Name, Meta: meta, Bundle: bundle, CreatedAt: meta.CreatedAt}
		if c.CreatedAt.IsZero() {
			c.CreatedAt = nameTime(newest.Name, newest.CreatedAt)
		}
		clusters[string(master)] = true
		found = append(found, c)
	}
	switch {
	case len(found) == 0:
		return Candidate{}, ErrWrongKey
	case len(clusters) > 1:
		e := &SeveralClustersError{}
		for _, c := range found {
			e.Prefixes = append(e.Prefixes, c.Prefix)
		}
		return Candidate{}, e
	}
	// The name says when: copies of a bundle keep its contents' time.
	best := slices.MaxFunc(found, func(a, b Candidate) int { return strings.Compare(a.Object, b.Object) })
	fc := cfg
	fc.Prefix = best.Prefix
	owner, ok, err := backup.ReadOwner(ctx, fc)
	if err != nil {
		return Candidate{}, fmt.Errorf("read who owns the storage: %w", err)
	}
	if ok {
		best.Owner = &owner
	}
	return best, nil
}

// FromBundle is the candidate of a backup file a person downloaded.
func FromBundle(bundle []byte, name, recoveryKey string) (Candidate, error) {
	_, meta, err := backup.Inspect(bundle, recoveryKey)
	if errors.Is(err, backup.ErrWrongRecoveryKey) {
		return Candidate{}, fmt.Errorf("%w (%s)", ErrWrongKey, name)
	} else if err != nil {
		return Candidate{}, err
	}
	return Candidate{File: true, Object: name, Meta: meta, Bundle: bundle, CreatedAt: meta.CreatedAt}, nil
}
