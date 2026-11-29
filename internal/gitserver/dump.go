package gitserver

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"

	"github.com/ridoysheikh/syncloud/internal/backup"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// Daily dumps of the built-in Git server to the recovery storage (Phase
// 29b): Forgejo's own dump (repositories and database) is written in its
// volume, streamed out over the exec relay, encrypted with the server's own
// key and uploaded. Restoring one is part of rebuilding a cluster (29c).

const (
	dumpEvery = 24 * time.Hour
	dumpKeep  = 7
	dumpRetry = time.Hour
	// repositoryDir is where Forgejo keeps repositories in its volume.
	repositoryDir = "/var/lib/gitea/git/repositories"
	// dumpFile is where Forgejo writes the dump, in its volume.
	// Its name must end in .tar.gz, or Forgejo appends that to it.
	dumpFile = "/var/lib/gitea/.syncloud-dump.tar.gz"
)

// DumpInfo is one stored dump.
type DumpInfo struct {
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"createdAt"`
}

func dumpName(t time.Time) string { return "git-" + t.UTC().Format("20060102T150405Z") + ".tgz.enc" }

func isDump(n string) bool { return strings.HasPrefix(n, "git-") && strings.HasSuffix(n, ".tgz.enc") }

// dumpsToKeep splits dump names into the newest keep and the rest.
func dumpsToKeep(names []string, keep int) (kept, drop []string) {
	var ds []string
	for _, n := range names {
		if isDump(n) {
			ds = append(ds, n)
		}
	}
	slices.Sort(ds)
	slices.Reverse(ds)
	if len(ds) <= keep {
		return ds, nil
	}
	return ds[:keep], ds[keep:]
}

// copyExec copies a command's output to w until it exits; a non-zero exit
// or a session that ends without exiting fails.
func copyExec(ctx context.Context, out <-chan *agentv1.ExecOutput, w io.Writer) (int64, error) {
	var n int64
	for {
		select {
		case <-ctx.Done():
			return n, ctx.Err()
		case o, ok := <-out:
			if !ok {
				return n, errors.New("the exec session ended unexpectedly")
			}
			if o.GetError() != "" {
				return n, errors.New(o.GetError())
			}
			if len(o.GetData()) > 0 {
				k, err := w.Write(o.GetData())
				n += int64(k)
				if err != nil {
					return n, err
				}
			}
			if o.GetExited() {
				if c := o.GetExitCode(); c != 0 {
					return n, fmt.Errorf("the command exited with code %d", c)
				}
				return n, nil
			}
		}
	}
}

func (m *Manager) storage() (backup.Storage, bool) {
	if m.Storage == nil {
		return backup.Storage{}, false
	}
	s, ok := m.Storage()
	if !ok {
		return backup.Storage{}, false
	}
	s.Prefix = s.Path("syncloud-git")
	return s, true
}

// dumpKey returns the key dumps are encrypted with, making it first.
func (m *Manager) dumpKey(ctx context.Context) ([]byte, error) {
	m.mu.Lock()
	s := m.s
	m.mu.Unlock()
	if s.DumpKey == "" {
		s.DumpKey = randomHex(32)
		if err := m.save(ctx, s); err != nil {
			return nil, err
		}
		m.mu.Lock()
		m.s.DumpKey = s.DumpKey
		m.mu.Unlock()
		if m.OnKey != nil {
			m.OnKey() // the next controller backup must carry it
		}
	}
	return hex.DecodeString(s.DumpKey)
}

func listDumps(ctx context.Context, cl *minio.Client, s backup.Storage) ([]DumpInfo, error) {
	out := []DumpInfo{}
	for o := range cl.ListObjects(ctx, s.Bucket, minio.ListObjectsOptions{Prefix: s.Prefix + "/"}) {
		if o.Err != nil {
			return nil, o.Err
		}
		if name := strings.TrimPrefix(o.Key, s.Prefix+"/"); isDump(name) {
			out = append(out, DumpInfo{Name: name, Size: o.Size, CreatedAt: o.LastModified.UTC()})
		}
	}
	slices.SortFunc(out, func(a, b DumpInfo) int { return strings.Compare(b.Name, a.Name) })
	return out, nil
}

// Dumps lists the stored dumps, newest first.
func (m *Manager) Dumps(ctx context.Context) ([]DumpInfo, error) {
	s, ok := m.storage()
	if !ok || m.S3 == nil {
		return []DumpInfo{}, nil
	}
	cl, err := m.S3(ctx, s.EndpointID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return listDumps(ctx, cl, s)
}

// ErrDumping means another dump is under way.
var ErrDumping = errors.New("a dump is already running")

// ErrNoStorage means the controller's backups have no recovery storage.
var ErrNoStorage = errors.New("no recovery storage: set up the controller's backups with an S3 connection first")

// Dump copies the server into the recovery storage now.
func (m *Manager) Dump(ctx context.Context) (DumpInfo, error) {
	if m.DumpHeld != nil && m.DumpHeld() {
		return DumpInfo{}, backup.ErrRecovering
	}
	if err := backup.StandbyError(m.Standby); err != nil {
		return DumpInfo{}, err
	}
	if !m.Status().Enabled {
		return DumpInfo{}, errors.New("the built-in Git server is off")
	}
	s, ok := m.storage()
	if !ok || m.S3 == nil {
		return DumpInfo{}, ErrNoStorage
	}
	if !m.dumping.TryLock() {
		return DumpInfo{}, ErrDumping
	}
	defer m.dumping.Unlock()
	now := time.Now().UTC()
	info, err := m.dump(ctx, s, now)
	m.mu.Lock()
	m.dumpTried, m.dumpErr = now, err
	if err == nil {
		m.dumpAt, m.dumpIn = now, s
	}
	m.mu.Unlock()
	return info, err
}

func (m *Manager) dump(ctx context.Context, s backup.Storage, now time.Time) (DumpInfo, error) {
	key, err := m.dumpKey(ctx)
	if err != nil {
		return DumpInfo{}, err
	}
	// A server with no repository yet has no repositories folder, and
	// forgejo dump fails without it.
	script := "mkdir -p " + repositoryDir + " && forgejo dump --type tar.gz --skip-log --skip-index --file " + dumpFile + " >/dev/null"
	if out, code, err := m.run(ctx, []string{"sh", "-c", script}); err != nil || code != 0 {
		return DumpInfo{}, fmt.Errorf("forgejo dump: exit %d %v %s", code, err, strings.TrimSpace(out))
	}
	defer func() { _, _, _ = m.run(context.WithoutCancel(ctx), []string{"rm", "-f", dumpFile}) }()
	cl, err := m.S3(ctx, s.EndpointID)
	if err != nil {
		return DumpInfo{}, err
	}
	pr, pw := io.Pipe()
	go func() {
		sw, err := backup.NewSealWriter(pw, key)
		if err == nil {
			// An error here fails the upload: nothing damaged is stored.
			if err = fetchFile(ctx, m.open, dumpFile, sw); err == nil {
				err = sw.Close()
			}
		}
		pw.CloseWithError(err)
	}()
	name := dumpName(now)
	up, err := cl.PutObject(ctx, s.Bucket, s.Path(name), pr, -1, minio.PutObjectOptions{ContentType: "application/octet-stream", PartSize: 16 << 20})
	_ = pr.CloseWithError(err)
	if err != nil {
		return DumpInfo{}, fmt.Errorf("upload the dump: %w", err)
	}
	if all, err := listDumps(ctx, cl, s); err == nil && !(m.Hold != nil && m.Hold("prune")) {
		names := make([]string, len(all))
		for i, x := range all {
			names[i] = x.Name
		}
		_, drop := dumpsToKeep(names, dumpKeep)
		for _, n := range drop {
			_ = cl.RemoveObject(ctx, s.Bucket, s.Path(n), minio.RemoveObjectOptions{})
		}
	}
	m.log.Info("git server dumped", "object", name, "bytes", up.Size)
	return DumpInfo{Name: name, Size: up.Size, CreatedAt: now}, nil
}

// DumpState is when the last dump in the current storage succeeded, when one
// was last tried and why it failed (for the protection page).
func (m *Manager) DumpState() (at, tried time.Time, err error) {
	s, ok := m.storage() // before the lock: it reads the backup settings
	m.mu.Lock()
	defer m.mu.Unlock()
	at = m.dumpAt
	if !ok || m.dumpIn != s {
		at = time.Time{}
	}
	return at, m.dumpTried, m.dumpErr
}

// dumpTick starts a due dump: daily while the server is ready.
func (m *Manager) dumpTick(ctx context.Context) {
	s, ok := m.storage()
	if !ok || backup.StandbyError(m.Standby) != nil || (m.DumpHeld != nil && m.DumpHeld()) || !m.Status().Enabled || m.Status().State != "ready" {
		return
	}
	at, tried, err := m.DumpState()
	now := time.Now()
	if at.IsZero() && tried.IsZero() {
		// After a restart: the newest dump in the storage says when.
		if ds, lerr := m.Dumps(ctx); lerr == nil && len(ds) > 0 {
			m.mu.Lock()
			m.dumpAt, m.dumpIn, at = ds[0].CreatedAt, s, ds[0].CreatedAt
			m.mu.Unlock()
		}
	}
	if (err != nil && now.Sub(tried) < dumpRetry) || (!at.IsZero() && now.Sub(at) < dumpEvery) {
		return
	}
	go func() {
		if _, err := m.Dump(context.WithoutCancel(ctx)); err != nil {
			m.log.Warn("git server dump", "err", err)
		}
	}()
}
