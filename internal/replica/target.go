package replica

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Target is a standby's copy. It holds no connection to the database between
// calls. After a restart it doesn't know where it stood and needs a new copy;
// the files still open.
type Target struct {
	path  string
	at    Position
	ready bool
}

func OpenTarget(path string) (*Target, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	return &Target{path: path}, nil
}

// Position is where the copy stands, and whether it follows the leader.
func (t *Target) Position() (Position, bool) { return t.at, t.ready }

// Restore replaces the copy with the output of Source.Snapshot. The old copy
// stays usable until all of the new one is on disk.
func (t *Target) Restore(r io.Reader, at Position) error {
	var size int64
	if err := binary.Read(r, binary.BigEndian, &size); err != nil {
		return err
	}
	db, wal := t.path+".new", t.path+".new-wal"
	defer os.Remove(db)
	defer os.Remove(wal)
	if err := receive(db, r, size); err != nil {
		return err
	}
	if err := receive(wal, r, at.Offset); err != nil {
		return err
	}
	t.ready = false
	// The old log goes first: replayed over the new file it would corrupt it.
	for _, old := range []string{t.path + "-wal", t.path + "-shm"} {
		if err := os.Remove(old); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(db, t.path); err != nil {
		return err
	}
	if at.Offset > 0 {
		if err := os.Rename(wal, t.path+"-wal"); err != nil {
			return err
		}
	}
	if err := syncDir(filepath.Dir(t.path)); err != nil {
		return err
	}
	t.at, t.ready = at, true
	return nil
}

func receive(path string, r io.Reader, n int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = io.CopyN(f, r, n); err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// Apply applies the chunk that follows the copy's position and returns the
// new position.
func (t *Target) Apply(c Chunk) (Position, error) {
	if !t.ready || c.From != t.at {
		return t.at, ErrResync
	}
	if c.Checkpoint {
		sum, err := t.fold()
		if err == nil && sum != c.Sum {
			err = fmt.Errorf("the copy differs from the leader's database: %w", ErrResync)
		}
		if err != nil {
			t.ready = false
			return t.at, err
		}
		t.at = Position{t.at.Generation + 1, 0}
		return t.at, nil
	}
	f, err := os.OpenFile(t.path+"-wal", os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return t.at, err
	}
	// Whatever an earlier failed write left behind goes.
	if err = f.Truncate(t.at.Offset); err == nil {
		if _, err = f.WriteAt(c.Data, t.at.Offset); err == nil {
			err = f.Sync()
		}
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return t.at, err
	}
	t.at.Offset += int64(len(c.Data))
	return t.at, nil
}

// fold checkpoints the copy and returns the hash of its database file.
func (t *Target) fold() ([32]byte, error) {
	db, err := sql.Open("sqlite", "file:"+t.path+"?_pragma=busy_timeout(5000)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		return [32]byte{}, err
	}
	var busy, frames, done int
	err = db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &done)
	if err == nil && busy != 0 {
		err = ErrBusy
	}
	if err = errors.Join(err, db.Close()); err != nil {
		return [32]byte{}, fmt.Errorf("checkpoint the copy: %w", err)
	}
	f, err := os.Open(t.path)
	if err != nil {
		return [32]byte{}, err
	}
	defer f.Close()
	return hashOf(f)
}
