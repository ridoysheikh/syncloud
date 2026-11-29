package gitserver

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	_ "modernc.org/sqlite" // the dump's database is rebuilt from its SQL export

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/system"
)

// Loading a dump into a new, empty server (Phase 29c). A dump is Forgejo's
// own: the repositories, the data folder and the database as SQL. It is laid
// out as the server's volume here, copied in, and unpacked while the server
// is stopped; the server then starts again with it.

const (
	volumeDir     = "/var/lib/gitea"
	restoreFile   = volumeDir + "/.syncloud-restore.tar.gz"
	restoreMarker = volumeDir + "/.syncloud-restoring"
	// restoredFile names the dump the server was loaded with.
	restoredFile = volumeDir + "/.syncloud-restored"
	// sendChunk is how much one command takes on its input.
	sendChunk = 256 << 10
)

// execFeed runs a command with input and waits for it to succeed.
type execFeed func(ctx context.Context, cmd []string, input []byte) error

// feed is execFeed over the exec relay.
func (m *Manager) feed(ctx context.Context, cmd []string, input []byte) error {
	if m.feedFn != nil {
		return m.feedFn(ctx, cmd, input)
	}
	s, err := m.Exec.Open(m.Sys.NodeID(), system.GitServerTaskID, cmd, false, 0, 0)
	if err != nil {
		return err
	}
	defer s.Close()
	for in := input; len(in) > 0; {
		n := min(32<<10, len(in))
		if err := s.Stdin(in[:n]); err != nil {
			return err
		}
		in = in[n:]
	}
	_, err = copyExec(ctx, s.Out, io.Discard)
	return err
}

// dumpPath is where a file of a dump belongs in the server's volume; false
// for files not restored.
func dumpPath(name string) (string, bool) {
	name = path.Clean(strings.TrimPrefix(name, "./"))
	if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
		return "", false
	}
	if rest, ok := strings.CutPrefix(name, "repos/"); ok {
		return "git/repositories/" + rest, true
	}
	rest, ok := strings.CutPrefix(name, "data/")
	if !ok {
		return "", false // the settings and the SQL export are used otherwise
	}
	top, _, _ := strings.Cut(rest, "/")
	// Queues and indexes are rebuilt; the database file was copied while it
	// was written to, so it is made from the SQL export instead.
	if strings.HasPrefix(top, ".syncloud") || top == "queues" || top == "indexers" || top == "tmp" || strings.HasPrefix(rest, "data/gitea.db") || strings.HasPrefix(rest, "..") {
		return "", false
	}
	return rest, true
}

// repackDump turns a dump into an archive to unpack over the server's
// volume. work is a folder for temporary files.
func repackDump(dump io.Reader, out io.Writer, work string) error {
	gz, err := gzip.NewReader(dump)
	if err != nil {
		return fmt.Errorf("the dump is damaged: %w", err)
	}
	tr := tar.NewReader(gz)
	ogz := gzip.NewWriter(out)
	tw := tar.NewWriter(ogz)
	var script []byte
	uid, gid := 1000, 1000
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("the dump is damaged: %w", err)
		}
		if h.Name == "forgejo-db.sql" || h.Name == "gitea-db.sql" {
			if script, err = io.ReadAll(tr); err != nil {
				return fmt.Errorf("the dump is damaged: %w", err)
			}
			uid, gid = h.Uid, h.Gid
			continue
		}
		name, ok := dumpPath(h.Name)
		if !ok || (h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeSymlink) {
			continue
		}
		nh := *h
		nh.Name, nh.Format = name, tar.FormatPAX
		if h.Typeflag == tar.TypeDir {
			nh.Name += "/"
		}
		if err := tw.WriteHeader(&nh); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := io.Copy(tw, tr); err != nil {
				return fmt.Errorf("the dump is damaged: %w", err)
			}
		}
	}
	if len(script) == 0 {
		return errors.New("the dump holds no database")
	}
	db := filepath.Join(work, "gitea.db")
	if err := buildDatabase(db, string(script)); err != nil {
		return fmt.Errorf("build the database from the dump: %w", err)
	}
	f, err := os.Open(db)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: "data/gitea.db", Mode: 0o600, Size: fi.Size(), ModTime: time.Now(), Uid: uid, Gid: gid, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err := io.Copy(tw, f); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return ogz.Close()
}

func buildDatabase(file, script string) error {
	_ = os.Remove(file)
	h, err := sql.Open("sqlite", file)
	if err != nil {
		return err
	}
	defer h.Close()
	if _, err := h.Exec(script); err != nil {
		return err
	}
	return h.Close()
}

// putFile copies a local file into the server's volume and checks that every
// byte arrived.
func (m *Manager) putFile(ctx context.Context, local, remote string) error {
	f, err := os.Open(local)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := output(ctx, m.open, ": > "+remote, 4<<10); err != nil {
		return err
	}
	sum := sha256.New()
	buf := make([]byte, sendChunk)
	for {
		n, err := io.ReadFull(f, buf)
		if n > 0 {
			sum.Write(buf[:n])
			if err := m.feed(ctx, []string{"sh", "-c", fmt.Sprintf("head -c %d >> %s", n, remote)}, buf[:n]); err != nil {
				return fmt.Errorf("copy into the server: %w", err)
			}
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		} else if err != nil {
			return err
		}
	}
	got, err := output(ctx, m.open, "sha256sum "+remote, 4<<10)
	if err != nil {
		return err
	}
	if fields := strings.Fields(string(got)); len(fields) == 0 || fields[0] != hex.EncodeToString(sum.Sum(nil)) {
		return errors.New("copy into the server: the checksum does not match")
	}
	return nil
}

// restoreScript unpacks the copy of the dump name with the server stopped and
// then ends it: Docker starts it again, with the restored data.
func restoreScript(name string) string {
	return `cd ` + volumeDir + ` || exit 1
pids=$(pidof forgejo gitea)
[ -z "$pids" ] || kill -STOP $pids
touch ` + restoreMarker + `
if ! tar -xzf ` + restoreFile + `; then
  [ -z "$pids" ] || kill -CONT $pids
  exit 1
fi
echo ` + name + ` > ` + restoredFile + `
rm -f ` + restoreFile + ` ` + restoreMarker + ` data/gitea.db-journal data/gitea.db-wal data/gitea.db-shm
echo restored
[ -z "$pids" ] || kill -KILL $pids`
}

// RestoreDump loads a dump (empty name: the newest) into the running server,
// which must have no repositories.
func (m *Manager) RestoreDump(ctx context.Context, name string) error {
	m.mu.Lock()
	enabled, key := m.s.Enabled, m.s.DumpKey
	m.mu.Unlock()
	if !enabled {
		return errors.New("the built-in Git server is off")
	}
	s, ok := m.storage()
	if !ok || m.S3 == nil {
		return ErrNoStorage
	}
	raw, err := hex.DecodeString(key)
	if err != nil || len(raw) == 0 {
		return fmt.Errorf("%w: no dump was ever made", backup.ErrNothingToRestore)
	}
	if !m.dumping.TryLock() {
		return errors.New("a dump or restore is already running")
	}
	defer m.dumping.Unlock()
	cl, err := m.S3(ctx, s.EndpointID)
	if err != nil {
		return err
	}
	all, err := listDumps(ctx, cl, s)
	if err != nil {
		return fmt.Errorf("list the dumps: %w", err)
	}
	if name == "" && len(all) > 0 {
		name = all[0].Name
	}
	if !slices.ContainsFunc(all, func(d DumpInfo) bool { return d.Name == name }) {
		if name == "" {
			return fmt.Errorf("%w: there is no dump in the recovery storage", backup.ErrNothingToRestore)
		}
		return fmt.Errorf("there is no dump %s", name)
	}
	// Already loaded with this dump (asked again after a restart).
	loaded, err := output(ctx, m.open, "cat "+restoredFile+" 2>/dev/null; true", 4<<10)
	if err != nil {
		return fmt.Errorf("look at the server: %w", err)
	}
	if strings.TrimSpace(string(loaded)) == name {
		return nil
	}
	// Never over a server that is in use.
	found, err := output(ctx, m.open, "ls -d "+repositoryDir+"/*/*.git >/dev/null 2>&1 && echo repository; test -f "+restoreMarker+" && echo restoring; true", 4<<10)
	if err != nil {
		return fmt.Errorf("look at the server: %w", err)
	}
	if strings.Contains(string(found), "repository") && !strings.Contains(string(found), "restoring") {
		return errors.New("the server already has repositories: a dump is loaded only into an empty one")
	}
	work, err := os.MkdirTemp(m.WorkDir, ".git-restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	obj, err := cl.GetObject(ctx, s.Bucket, s.Path(name), minio.GetObjectOptions{})
	if err != nil {
		return err
	}
	defer obj.Close()
	plain, err := backup.NewOpenReader(obj, raw)
	if err != nil {
		return fmt.Errorf("open %s: %w", name, err)
	}
	local := filepath.Join(work, "restore.tar.gz")
	out, err := os.Create(local)
	if err != nil {
		return err
	}
	err = repackDump(plain, out, work)
	if err == nil {
		// The end of the dump is checked too: a cut one fails here.
		_, err = io.Copy(io.Discard, plain)
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", name, err)
	}
	if err := m.putFile(ctx, local, restoreFile); err != nil {
		return err
	}
	// The script's last step ends the server, which may end the session
	// before its result arrives: what it printed says whether it finished.
	said, err := output(ctx, m.open, restoreScript(name), 64<<10)
	if !strings.Contains(string(said), "restored") {
		return fmt.Errorf("unpack the dump in the server: %v %s", err, strings.TrimSpace(string(said)))
	}
	m.mu.Lock()
	m.ready = false // checked again once it is back
	m.mu.Unlock()
	m.Kick()
	m.log.Info("git server restored", "dump", name)
	return nil
}
