package replica

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

type rig struct {
	t      *testing.T
	ctx    context.Context
	path   string
	st     *store.Store
	src    *Source
	batch  int
	target string
	tgt    *Target
	pos    Position
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, ctx: context.Background(), path: filepath.Join(t.TempDir(), "leader.db"), target: filepath.Join(t.TempDir(), "standby.db")}
	st, err := store.OpenWith(r.ctx, r.path, store.Options{ManualCheckpoint: true})
	if err != nil {
		t.Fatal(err)
	}
	r.st = st
	r.src = NewSource(st, r.path)
	// The source's descriptor on the database is closed last: closing it
	// earlier would drop SQLite's locks on the file.
	t.Cleanup(func() { st.Close(); r.src.Close() })
	r.exec("CREATE TABLE pairs (batch INTEGER NOT NULL, half INTEGER NOT NULL, pad BLOB)")
	return r
}

func (r *rig) exec(query string, args ...any) {
	r.t.Helper()
	if _, err := r.st.W.ExecContext(r.ctx, query, args...); err != nil {
		r.t.Fatal(err)
	}
}

// write commits n transactions of two rows each.
func (r *rig) write(n, pad int) {
	r.t.Helper()
	for range n {
		r.batch++
		tx, err := r.st.W.BeginTx(r.ctx, nil)
		if err != nil {
			r.t.Fatal(err)
		}
		for half := range 2 {
			if _, err := tx.Exec("INSERT INTO pairs VALUES (?, ?, ?)", r.batch, half, make([]byte, pad)); err != nil {
				r.t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			r.t.Fatal(err)
		}
	}
}

// follow gives the standby a full copy.
func (r *rig) follow() {
	r.t.Helper()
	var buf bytes.Buffer
	at, err := r.src.Snapshot(r.ctx, &buf)
	if err != nil {
		r.t.Fatal(err)
	}
	if r.tgt, err = OpenTarget(r.target); err != nil {
		r.t.Fatal(err)
	}
	if err := r.tgt.Restore(&buf, at); err != nil {
		r.t.Fatal(err)
	}
	r.pos = at
}

func (r *rig) next(from Position) (Chunk, error) {
	ctx, cancel := context.WithTimeout(r.ctx, 300*time.Millisecond)
	defer cancel()
	return r.src.Next(ctx, from)
}

// step applies one chunk.
func (r *rig) step() {
	r.t.Helper()
	c, err := r.next(r.pos)
	if err != nil {
		r.t.Fatalf("next from %+v: %v", r.pos, err)
	}
	if r.pos, err = r.tgt.Apply(c); err != nil {
		r.t.Fatalf("apply: %v", err)
	}
}

func (r *rig) sync() {
	r.t.Helper()
	for r.pos != r.src.End() {
		r.step()
	}
}

func (r *rig) checkpoint() {
	r.t.Helper()
	if err := r.src.Checkpoint(r.ctx, r.pos); err != nil {
		r.t.Fatal(err)
	}
}

// rows opens a copy of the standby's files, checks it and counts its rows.
func (r *rig) rows() int {
	r.t.Helper()
	dir := r.t.TempDir()
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(r.target + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "copy.db"+suffix), data, 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "copy.db"))
	if err != nil {
		r.t.Fatal(err)
	}
	defer db.Close()
	var ok string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&ok); err != nil || ok != "ok" {
		r.t.Fatalf("integrity_check: %q %v", ok, err)
	}
	var rows, halves int
	if err := db.QueryRow("SELECT COUNT(*) FROM pairs").Scan(&rows); err != nil {
		r.t.Fatal(err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM (SELECT batch FROM pairs GROUP BY batch HAVING COUNT(*) <> 2)").Scan(&halves); err != nil || halves != 0 {
		r.t.Fatalf("%d transactions arrived in part (%v)", halves, err)
	}
	return rows
}

func sum(t *testing.T, path string) [32]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data)
}

func TestCopyIsIdenticalAfterThreeCheckpoints(t *testing.T) {
	r := newRig(t)
	r.write(10, 100)
	r.follow()
	for range 3 {
		r.write(40, 2000)
		r.sync()
		r.checkpoint()
		r.sync()
		if got := r.rows(); got != 2*r.batch {
			t.Fatalf("standby has %d rows, leader %d", got, 2*r.batch)
		}
		if sum(t, r.target) != sum(t, r.path) {
			t.Fatal("the database files differ after a checkpoint")
		}
	}
}

func TestUncommittedWritesAreNotSent(t *testing.T) {
	r := newRig(t)
	r.follow()
	r.write(1, 100)
	r.sync()
	before := r.src.End()

	conn, err := r.st.W.Conn(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A tiny cache makes SQLite write pages to the log before the commit.
	for _, q := range []string{"PRAGMA cache_size=1", "BEGIN"} {
		if _, err := conn.ExecContext(r.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 200 {
		if _, err := conn.ExecContext(r.ctx, "INSERT INTO pairs VALUES (?, 0, ?)", 1000+i, make([]byte, 3000)); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(r.path + "-wal")
	if err != nil || info.Size() <= before.Offset {
		t.Fatalf("nothing spilled into the log: %v", err)
	}
	if end := r.src.End(); end != before {
		t.Fatalf("uncommitted pages moved the end from %+v to %+v", before, end)
	}
	if _, err := r.next(r.pos); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Next = %v, want to wait", err)
	}
	if _, err := conn.ExecContext(r.ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	r.write(3, 100)
	r.sync()
	if got := r.rows(); got != 2*r.batch {
		t.Fatalf("standby has %d rows, want %d", got, 2*r.batch)
	}
}

func TestTornTailOpens(t *testing.T) {
	r := newRig(t)
	r.write(5, 500)
	r.follow()
	r.write(20, 2000)
	c, err := r.next(r.pos)
	if err != nil {
		t.Fatal(err)
	}
	// The standby dies half way through writing a chunk.
	f, err := os.OpenFile(r.target+"-wal", os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(c.Data[:len(c.Data)/2+7], c.From.Offset); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if got := r.rows(); got < 10 || got > 2*r.batch {
		t.Fatalf("standby has %d rows", got)
	}
	// After a restart it doesn't know where it was.
	again, err := OpenTarget(r.target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.Apply(c); !errors.Is(err, ErrResync) {
		t.Fatalf("Apply after a restart = %v, want ErrResync", err)
	}
}

func TestReadersDuringCheckpoint(t *testing.T) {
	r := newRig(t)
	r.follow()
	r.write(10, 1000)
	reader, err := r.st.R.BeginTx(r.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var seen int
	if err := reader.QueryRow("SELECT COUNT(*) FROM pairs").Scan(&seen); err != nil {
		t.Fatal(err)
	}
	r.write(10, 1000)
	r.sync()
	if err := r.src.Checkpoint(r.ctx, r.pos); !errors.Is(err, ErrBusy) {
		t.Fatalf("checkpoint with an old reader = %v, want ErrBusy", err)
	}
	r.write(5, 1000)
	r.sync()
	reader.Rollback()
	r.checkpoint()
	r.sync()
	if got := r.rows(); got != 2*r.batch {
		t.Fatalf("standby has %d rows, want %d", got, 2*r.batch)
	}
	if sum(t, r.target) != sum(t, r.path) {
		t.Fatal("the database files differ")
	}
}

// A reader of the newest data lets every page reach the database file but
// keeps the log from restarting: the next write restarts it.
func TestRestartAfterBusyCheckpointNeedsNoFullCopy(t *testing.T) {
	r := newRig(t)
	r.follow()
	r.write(10, 1000)
	r.sync()
	reader, err := r.st.R.BeginTx(r.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var seen int
	if err := reader.QueryRow("SELECT COUNT(*) FROM pairs").Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if err := r.src.Checkpoint(r.ctx, r.pos); !errors.Is(err, ErrBusy) {
		t.Fatalf("checkpoint = %v, want ErrBusy", err)
	}
	reader.Rollback()
	r.write(2, 100)
	r.sync()
	if got := r.rows(); got != 2*r.batch {
		t.Fatalf("standby has %d rows, want %d", got, 2*r.batch)
	}
}

func TestCheckpointByAnotherProcessResyncs(t *testing.T) {
	for name, writesToo := range map[string]bool{"checkpoint": false, "write and checkpoint": true} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.follow()
			r.write(5, 100)
			r.sync()
			other, err := sql.Open("sqlite", "file:"+r.path+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			if writesToo {
				if _, err := other.Exec("INSERT INTO pairs VALUES (99, 0, NULL), (99, 1, NULL)"); err != nil {
					t.Fatal(err)
				}
			}
			var busy, log, done int
			if err := other.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &log, &done); err != nil || busy != 0 {
				t.Fatalf("checkpoint: %d %v", busy, err)
			}
			r.write(5, 100)
			if _, err := r.next(r.pos); !errors.Is(err, ErrResync) {
				t.Fatalf("Next = %v, want ErrResync", err)
			}
		})
	}
}

func TestSlowTargetIsDropped(t *testing.T) {
	r := newRig(t)
	r.follow()
	slow := r.pos
	r.write(2, 100)
	if err := r.src.Checkpoint(r.ctx, slow); !errors.Is(err, ErrBehind) {
		t.Fatalf("checkpoint a little ahead of a standby = %v, want ErrBehind", err)
	}
	r.src.DropAt = 64 << 10
	r.write(40, 2000)
	if err := r.src.Checkpoint(r.ctx, slow); err != nil {
		t.Fatalf("checkpoint far ahead of a standby: %v", err)
	}
	if _, err := r.next(slow); !errors.Is(err, ErrResync) {
		t.Fatalf("Next for the dropped standby = %v, want ErrResync", err)
	}
	r.follow()
	r.write(1, 100)
	r.sync()
	if got := r.rows(); got != 2*r.batch {
		t.Fatalf("standby has %d rows, want %d", got, 2*r.batch)
	}
}

func TestCheckpointIsDueBySizeOrAge(t *testing.T) {
	r := newRig(t)
	now := time.Now()
	r.src.At, r.src.Every = 64<<10, time.Hour
	r.write(1, 100)
	r.follow()
	r.checkpoint()
	r.write(1, 100)
	if r.src.Due(now) {
		t.Fatal("due after one small write")
	}
	if !r.src.Due(now.Add(2 * time.Hour)) {
		t.Fatal("not due after two hours")
	}
	r.write(40, 2000)
	if !r.src.Due(now) {
		t.Fatal("not due with a large log")
	}
}

func TestRandomKillsNeverCorrupt(t *testing.T) {
	r := newRig(t)
	r.follow()
	rnd := rand.New(rand.NewSource(20261229))
	full, checkpoints := 0, 0
	for round := range 200 {
		if rnd.Intn(3) != 0 {
			r.write(1+rnd.Intn(4), rnd.Intn(5000))
		}
		c, err := r.next(r.pos)
		switch {
		case errors.Is(err, ErrResync):
			r.follow()
			full++
		case errors.Is(err, context.DeadlineExceeded):
		case err != nil:
			t.Fatalf("round %d: %v", round, err)
		default:
			switch rnd.Intn(8) {
			case 0: // the standby dies half way through the chunk
				if len(c.Data) > 0 {
					f, err := os.OpenFile(r.target+"-wal", os.O_WRONLY|os.O_CREATE, 0o600)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := f.WriteAt(c.Data[:rnd.Intn(len(c.Data))], c.From.Offset); err != nil {
						t.Fatal(err)
					}
					f.Close()
					r.rows()
					r.follow()
					full++
				}
			case 1: // the standby is slow this round
			default:
				if r.pos, err = r.tgt.Apply(c); err != nil {
					t.Fatalf("round %d apply: %v", round, err)
				}
			}
		}
		switch rnd.Intn(20) {
		case 0: // the leader restarts
			r.st.Close()
			r.src.Close()
			st, err := store.OpenWith(r.ctx, r.path, store.Options{ManualCheckpoint: true})
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
			r.st, r.src = st, NewSource(st, r.path)
			t.Cleanup(func() { st.Close() })
		case 1, 2, 3:
			switch err := r.src.Checkpoint(r.ctx, r.pos); {
			case err == nil:
				checkpoints++
			case !errors.Is(err, ErrBehind):
				t.Fatalf("round %d checkpoint: %v", round, err)
			}
		}
		if got := r.rows(); got > 2*r.batch {
			t.Fatalf("round %d: standby has %d rows, leader %d", round, got, 2*r.batch)
		}
	}
	for {
		if r.pos == r.src.End() {
			break
		}
		c, err := r.next(r.pos)
		if errors.Is(err, ErrResync) {
			r.follow()
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if r.pos, err = r.tgt.Apply(c); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.rows(); got != 2*r.batch {
		t.Fatalf("standby ends with %d rows, leader has %d", got, 2*r.batch)
	}
	if full == 0 || checkpoints < 3 {
		t.Fatalf("the run exercised too little: %d full copies, %d checkpoints", full, checkpoints)
	}
}
