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

// Daily dumps, and one within minutes of a push (Phase 30f), of the built-in Git server to the recovery storage (Phase
// 29b): Forgejo's own dump (repositories and database) is written in its
// volume, streamed out over the exec relay, encrypted with the server's own
// key and uploaded. Restoring one is part of rebuilding a cluster (29c).

const (
	dumpEvery = 24 * time.Hour
	dumpKeep  = 7
	dumpRetry = time.Hour
	// pushDumpEvery is the least time between dumps, so that one of a push
	// finishes within five minutes of it; the newest pushDumpKeep stay. A
	// dump holds the whole server: one that takes longer than dumpSlow waits
	// ten times its length for the next.
	pushDumpEvery = 4 * time.Minute
	dumpSlow      = time.Minute
	pushDumpKeep  = 6
	// dumpMarker is as old as the newest dump in this server.
	dumpMarker = "/var/lib/gitea/.syncloud-dumped"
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

func pushDumpName(t time.Time) string {
	return "git-" + t.UTC().Format("20060102T150405Z") + "-push.tgz.enc"
}

func isPushDump(n string) bool { return isDump(n) && strings.HasSuffix(n, "-push.tgz.enc") }

// pruneDumps lists the dumps to remove, the daily ones and those of pushes
// counted apart.
func pruneDumps(names []string) []string {
	var daily, pushed []string
	for _, n := range names {
		if isPushDump(n) {
			pushed = append(pushed, n)
		} else {
			daily = append(daily, n)
		}
	}
	_, a := dumpsToKeep(daily, dumpKeep)
	_, b := dumpsToKeep(pushed, pushDumpKeep)
	return append(a, b...)
}

// dumpDue says whether the daily dump is due and, if not, whether it is late
// enough to look for pushes. took is how long the last dump ran.
func dumpDue(dailyAt, at, now time.Time, took time.Duration) (daily, push bool) {
	wait := pushDumpEvery
	if took > dumpSlow {
		wait = max(wait, 10*took)
	}
	daily = dailyAt.IsZero() || now.Sub(dailyAt) >= dumpEvery
	return daily, !daily && now.Sub(at) >= wait
}

// pushedSinceDump reports whether a repository changed after the newest dump.
func (m *Manager) pushedSinceDump(ctx context.Context) (bool, error) {
	out, err := output(ctx, m.open, "if [ -f "+dumpMarker+" ]; then find "+repositoryDir+" -newer "+dumpMarker+" | head -n 1; else echo changed; fi", 4<<10)
	return strings.TrimSpace(string(out)) != "", err
}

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
func (m *Manager) Dump(ctx context.Context) (DumpInfo, error) { return m.takeDump(ctx, false) }

func (m *Manager) takeDump(ctx context.Context, push bool) (DumpInfo, error) {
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
	name := dumpName(now)
	if push {
		name = pushDumpName(now)
	}
	info, err := m.dump(ctx, s, now, name)
	m.mu.Lock()
	m.dumpTried, m.dumpErr = now, err
	if err == nil {
		m.dumpTook = time.Since(now)
		if m.dumpIn != s {
			m.dumpDaily = time.Time{}
		}
		m.dumpAt, m.dumpIn = now, s
		if !push {
			m.dumpDaily = now
		}
	}
	m.mu.Unlock()
	return info, err
}

func (m *Manager) dump(ctx context.Context, s backup.Storage, now time.Time, name string) (DumpInfo, error) {
	key, err := m.dumpKey(ctx)
	if err != nil {
		return DumpInfo{}, err
	}
	// A server with no repository yet has no repositories folder, and
	// forgejo dump fails without it.
	// The marker is made before, and counts only when the dump was made.
	script := "mkdir -p " + repositoryDir + " && touch " + dumpMarker + ".next && forgejo dump --type tar.gz --skip-log --skip-index --file " + dumpFile + " >/dev/null"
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
		for _, n := range pruneDumps(names) {
			_ = cl.RemoveObject(ctx, s.Bucket, s.Path(n), minio.RemoveObjectOptions{})
		}
	}
	if out, code, err := m.run(context.WithoutCancel(ctx), []string{"mv", dumpMarker + ".next", dumpMarker}); err != nil || code != 0 {
		m.log.Warn("git server dump marker", "exit", code, "output", strings.TrimSpace(out), "err", err)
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

// dumpTick starts a due dump: daily while the server is ready, and after a
// push.
func (m *Manager) dumpTick(ctx context.Context) {
	s, ok := m.storage()
	if !ok || backup.StandbyError(m.Standby) != nil || (m.DumpHeld != nil && m.DumpHeld()) || !m.Status().Enabled || m.Status().State != "ready" {
		return
	}
	at, tried, err := m.DumpState()
	now := time.Now()
	if at.IsZero() && tried.IsZero() {
		// After a restart: the newest dumps in the storage say when.
		if ds, lerr := m.Dumps(ctx); lerr == nil && len(ds) > 0 {
			m.mu.Lock()
			m.dumpAt, m.dumpIn, at = ds[0].CreatedAt, s, ds[0].CreatedAt
			if i := slices.IndexFunc(ds, func(d DumpInfo) bool { return !isPushDump(d.Name) }); i >= 0 {
				m.dumpDaily = ds[i].CreatedAt
			}
			m.mu.Unlock()
		}
	}
	if err != nil && now.Sub(tried) < dumpRetry {
		return
	}
	m.mu.Lock()
	dailyAt, looked, took := m.dumpDaily, m.pushLooked, m.dumpTook
	if m.dumpIn != s {
		dailyAt = time.Time{}
	}
	m.mu.Unlock()
	daily, push := dumpDue(dailyAt, at, now, took)
	if push {
		// Looked for once a minute.
		if now.Sub(looked) < time.Minute {
			return
		}
		m.mu.Lock()
		m.pushLooked = now
		m.mu.Unlock()
		changed, cerr := m.pushedSinceDump(ctx)
		if cerr != nil {
			m.log.Debug("look for pushes", "err", cerr)
		}
		push = changed && cerr == nil
	}
	if !daily && !push {
		return
	}
	go func() {
		if _, err := m.takeDump(context.WithoutCancel(ctx), push); err != nil && !errors.Is(err, ErrDumping) {
			m.log.Warn("git server dump", "err", err)
		}
	}()
}
