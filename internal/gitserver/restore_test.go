package gitserver

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/ridoysheikh/syncloud/internal/backup"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
)

func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o600, Size: int64(len(files[n])), Typeflag: tar.TypeReg, Uid: 1000, Gid: 1000}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, files[n]); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	return b.Bytes()
}

func untar(t *testing.T, b []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		} else if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		out[h.Name] = string(data)
	}
}

// userIn is the name in the user table of a database file's bytes.
func userIn(t *testing.T, db string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "g.db")
	if err := os.WriteFile(p, []byte(db), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	var name string
	if err := h.QueryRow("SELECT name FROM user").Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

func forgejoDump(t *testing.T, user string) []byte {
	return tarGz(t, map[string]string{
		"app.ini":                                   "top",
		"forgejo-db.sql":                            "CREATE TABLE `user` (`name` TEXT);\nCREATE INDEX `i` ON `user` (`name`);\nINSERT INTO `user` (`name`) VALUES ('" + user + "');\n",
		"repos/syncloud/web.git/HEAD":               "ref: refs/heads/main\n",
		"data/custom/conf/app.ini":                  "[security]\n",
		"data/data/gitea.db":                        "copied while running",
		"data/data/avatars/a1":                      "png",
		"data/jwt/private.pem":                      "pem",
		"data/queues/common/CURRENT":                "q",
		"data/indexers/x":                           "i",
		"data/tmp/y":                                "t",
		"data/.syncloud-restored":                   "an earlier restore",
		"data/../../etc/passwd":                     "escape",
		"repos/syncloud/web.git/objects/info/packs": "\n",
	})
}

// A dump is laid out as the server's volume, its database built from the SQL
// export rather than the copy taken while it ran.
func TestRepackDump(t *testing.T) {
	var out bytes.Buffer
	if err := repackDump(bytes.NewReader(forgejoDump(t, "semi;colon")), &out, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	got := untar(t, out.Bytes())
	var names []string
	for n := range got {
		names = append(names, n)
	}
	slices.Sort(names)
	want := []string{"custom/conf/app.ini", "data/avatars/a1", "data/gitea.db", "git/repositories/syncloud/web.git/HEAD", "git/repositories/syncloud/web.git/objects/info/packs", "jwt/private.pem"}
	if !slices.Equal(names, want) {
		t.Errorf("files %v", names)
	}
	if u := userIn(t, got["data/gitea.db"]); u != "semi;colon" {
		t.Errorf("database user %q", u)
	}
	if err := repackDump(bytes.NewReader(tarGz(t, map[string]string{"repos/a": "x"})), io.Discard, t.TempDir()); err == nil {
		t.Error("a dump without its database was accepted")
	}
}

// container is the server's volume as the restore sees it.
type container struct {
	repos, marker bool
	files         map[string][]byte
	scripts       []string
	lose          bool   // input loses bytes on the way
	done          string // the dump an unpack finished with
}

func (c *container) open(cmd []string) (<-chan *agentv1.ExecOutput, func(), error) {
	script := cmd[len(cmd)-1]
	c.scripts = append(c.scripts, script)
	out := ""
	switch {
	case strings.HasPrefix(script, "cat "):
		out = c.done
	case strings.Contains(script, "kill -STOP"):
		out = "restored\n"
	case strings.HasPrefix(script, "sha256sum "):
		sum := sha256.Sum256(c.files[strings.Fields(script)[1]])
		out = hex.EncodeToString(sum[:]) + "  f\n"
	case strings.HasPrefix(script, ": > "):
		c.files[strings.Fields(script)[2]] = nil
	case strings.Contains(script, ".git"):
		if c.repos {
			out += "repository\n"
		}
		if c.marker {
			out += "restoring\n"
		}
	default:
		return nil, nil, fmt.Errorf("unexpected script %q", script)
	}
	ch := make(chan *agentv1.ExecOutput, 2)
	ch <- &agentv1.ExecOutput{Data: []byte(out)}
	ch <- &agentv1.ExecOutput{Exited: true}
	close(ch)
	return ch, func() {}, nil
}

func (c *container) feed(_ context.Context, cmd []string, input []byte) error {
	var n int
	var path string
	if _, err := fmt.Sscanf(cmd[len(cmd)-1], "head -c %d >> %s", &n, &path); err != nil || n != len(input) {
		return fmt.Errorf("unexpected input command %q (%d bytes)", cmd, len(input))
	}
	if c.lose {
		input = input[:len(input)-1]
	}
	c.files[path] = append(c.files[path], input...)
	return nil
}

func (c *container) restored() bool {
	return slices.ContainsFunc(c.scripts, func(s string) bool { return strings.Contains(s, "kill -STOP") })
}

func TestRestoreDump(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "rec")
	key := strings.Repeat("ab", 32)
	raw, _ := hex.DecodeString(key)
	put := func(name, user string) {
		var b bytes.Buffer
		w, _ := backup.NewSealWriter(&b, raw)
		w.Write(forgejoDump(t, user))
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		s.Put("rec", "prod/syncloud-git/"+name, b.Bytes(), time.Now())
	}
	put("git-20260101T000000Z.tgz.enc", "older")
	put("git-20260201T000000Z.tgz.enc", "newest")
	fresh := func(c *container) *Manager {
		m := &Manager{log: slog.New(slog.NewTextHandler(io.Discard, nil)), s: state{Enabled: true, DumpKey: key},
			Storage: func() (backup.Storage, bool) {
				return backup.Storage{EndpointID: "e", Bucket: "rec", Prefix: "prod"}, true
			},
			S3: func(context.Context, string) (*minio.Client, error) {
				return minio.New(strings.TrimPrefix(s.URL, "http://"), &minio.Options{Creds: credentials.NewStaticV4("a", "s", ""), Region: "us-east-1", BucketLookup: minio.BucketLookupPath})
			},
			WorkDir: t.TempDir(), openFn: c.open, feedFn: c.feed, kick: make(chan struct{}, 1), ready: true}
		return m
	}

	c := &container{files: map[string][]byte{}}
	m := fresh(c)
	if err := m.RestoreDump(ctx, ""); err != nil {
		t.Fatal(err)
	}
	sent := c.files["/var/lib/gitea/.syncloud-restore.tar.gz"]
	if !c.restored() || userIn(t, untar(t, sent)["data/gitea.db"]) != "newest" {
		t.Errorf("restored %v", c.scripts)
	}
	if m.ready {
		t.Error("the server is not checked again after the restart")
	}
	if left, _ := os.ReadDir(m.WorkDir); len(left) != 0 {
		t.Errorf("work files left: %v", left)
	}
	c = &container{files: map[string][]byte{}}
	if err := fresh(c).RestoreDump(ctx, "git-20260101T000000Z.tgz.enc"); err != nil || userIn(t, untar(t, c.files["/var/lib/gitea/.syncloud-restore.tar.gz"])["data/gitea.db"]) != "older" {
		t.Errorf("a named dump: %v", err)
	}
	if err := fresh(&container{files: map[string][]byte{}}).RestoreDump(ctx, "git-nope.tgz.enc"); err == nil {
		t.Error("an unknown dump was accepted")
	}
	// Repositories already there are not overwritten…
	c = &container{repos: true, files: map[string][]byte{}}
	if err := fresh(c).RestoreDump(ctx, ""); err == nil || c.restored() || len(c.files) != 0 {
		t.Errorf("over existing repositories: %v %v", err, c.scripts)
	}
	// …unless they are what an interrupted restore left.
	c = &container{repos: true, marker: true, files: map[string][]byte{}}
	if err := fresh(c).RestoreDump(ctx, ""); err != nil || !c.restored() {
		t.Errorf("after an interrupted restore: %v", err)
	}
	// Asked again after the unpack finished (the controller restarted before
	// it noted that), it is done; and the script records which dump it was.
	c = &container{repos: true, done: "git-20260201T000000Z.tgz.enc\n", files: map[string][]byte{}}
	if err := fresh(c).RestoreDump(ctx, ""); err != nil || c.restored() || len(c.files) != 0 {
		t.Errorf("already loaded: %v %v", err, c.scripts)
	}
	c = &container{files: map[string][]byte{}}
	if err := fresh(c).RestoreDump(ctx, ""); err != nil || !slices.ContainsFunc(c.scripts, func(s string) bool {
		return strings.Contains(s, "echo git-20260201T000000Z.tgz.enc > /var/lib/gitea/.syncloud-restored")
	}) {
		t.Errorf("not recorded: %v %v", err, c.scripts)
	}
	// An empty storage has nothing to restore, said as such.
	empty := fresh(&container{files: map[string][]byte{}})
	empty.Storage = func() (backup.Storage, bool) {
		return backup.Storage{EndpointID: "e", Bucket: "rec", Prefix: "nothing"}, true
	}
	if err := empty.RestoreDump(ctx, ""); !errors.Is(err, backup.ErrNothingToRestore) {
		t.Errorf("no dump: %v", err)
	}
	// A copy that arrives damaged changes nothing.
	c = &container{lose: true, files: map[string][]byte{}}
	if err := fresh(c).RestoreDump(ctx, ""); err == nil || c.restored() {
		t.Errorf("a damaged copy: %v %v", err, c.scripts)
	}
}
