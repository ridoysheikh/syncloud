// Package replica keeps a standby controller's copy of the SQLite database
// byte for byte the same as the leader's.
//
// The leader opens the database with automatic checkpoints off and sends the
// standbys every committed transaction in the write-ahead log. Only once they
// have them does it fold the log into the database, and they do the same.
package replica

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// Position is a place in the write-ahead log. A generation is one life of the
// -wal file.
type Position struct {
	Generation uint64
	Offset     int64
}

// Chunk is what a standby applies next: whole committed transactions, or the
// news that the log was folded into the database, with the database's hash.
type Chunk struct {
	From       Position
	Data       []byte
	Checkpoint bool
	Sum        [32]byte
}

var (
	ErrResync = errors.New("a full copy is needed")
	ErrBusy   = errors.New("readers kept the log from being folded into the database")
	ErrBehind = errors.New("a standby doesn't have everything yet")
)

const (
	chunkSize = 4 << 20
	poll      = 50 * time.Millisecond
)

// closed is how the generation before this one ended.
type closed struct {
	end int64
	sum [32]byte
}

// Source reads the leader's log. Close it after the store: closing a file of
// the database drops every lock the process holds on it, SQLite's included.
type Source struct {
	// The log is folded into the database once it has At bytes or Every has
	// passed. A standby more than DropAt behind is not waited for.
	At, DropAt int64
	Every      time.Duration

	st   *store.Store
	path string

	copying sync.RWMutex // held for reading while a full copy is taken

	mu     sync.Mutex
	db     *os.File // the database file, kept open until Close
	gen    uint64
	log    header
	open   bool      // this generation has a header
	end    int64     // just after the last committed transaction
	expect uint32    // the salt the next log has when only we restarted it
	folded *[32]byte // all of the log is in the database, but it did not restart
	prev   *closed
	last   time.Time
}

func NewSource(st *store.Store, path string) *Source {
	var seed [8]byte
	_, _ = rand.Read(seed[:])
	return &Source{
		At: 16 << 20, DropAt: 64 << 20, Every: time.Hour,
		st: st, path: path, last: time.Now(),
		// Positions from an earlier run must not match.
		gen: binary.BigEndian.Uint64(seed[:]) >> 1,
	}
}

func (s *Source) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// database returns the open database file and its state.
func (s *Source) database() (*os.File, os.FileInfo, error) {
	if s.db == nil {
		f, err := os.Open(s.path)
		if err != nil {
			return nil, nil, err
		}
		s.db = f
	}
	info, err := s.db.Stat()
	return s.db, info, err
}

// forget ends the generation without saying how: standbys copy everything.
func (s *Source) forget() {
	s.gen++
	s.open, s.end, s.expect, s.folded, s.prev = false, 0, 0, nil, nil
}

// restarted handles a log that began again, or vanished, without Checkpoint.
func (s *Source) restarted(next *header) {
	// After a checkpoint that readers kept from restarting the log, the next
	// write restarts it: nothing is lost then.
	if s.folded != nil && next != nil && next.salt[0] == s.log.salt[0]+1 {
		done := &closed{s.end, *s.folded}
		s.forget()
		s.prev = done
		return
	}
	s.forget()
}

// refresh moves end to the newest committed transaction. s.mu is held.
func (s *Source) refresh() error {
	f, err := os.Open(s.path + "-wal")
	if errors.Is(err, os.ErrNotExist) {
		if s.open {
			s.restarted(nil)
		}
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	h, ok, err := readHeader(f)
	if err != nil {
		return err
	}
	if !ok {
		if s.open {
			s.restarted(nil)
		}
		return nil
	}
	if s.open && h.salt != s.log.salt {
		s.restarted(&h)
	}
	if !s.open {
		if s.expect != 0 && h.salt[0] != s.expect {
			s.forget() // someone else restarted it too
		}
		s.log, s.open, s.end, s.expect = h, true, 0, 0
	}
	end, err := committed(f, s.log, s.end)
	if err != nil {
		return err
	}
	if end != s.end {
		s.end, s.folded = end, nil
	}
	return nil
}

// End is the position after the last committed transaction.
func (s *Source) End() Position {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.refresh() // Next reports what is wrong
	return Position{s.gen, s.end}
}

// Next returns what follows from, waiting until there is something.
func (s *Source) Next(ctx context.Context, from Position) (Chunk, error) {
	for {
		c, ok, err := s.chunk(from)
		if err != nil || ok {
			return c, err
		}
		select {
		case <-ctx.Done():
			return Chunk{}, ctx.Err()
		case <-time.After(poll):
		}
	}
}

func (s *Source) chunk(from Position) (Chunk, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refresh(); err != nil {
		return Chunk{}, false, err
	}
	if s.prev != nil && from == (Position{s.gen - 1, s.prev.end}) {
		return Chunk{From: from, Checkpoint: true, Sum: s.prev.sum}, true, nil
	}
	if from.Generation != s.gen || from.Offset > s.end {
		return Chunk{}, false, ErrResync
	}
	if from.Offset == s.end {
		return Chunk{}, false, nil
	}
	f, err := os.Open(s.path + "-wal")
	if err != nil {
		return Chunk{}, false, ErrResync
	}
	defer f.Close()
	stop, err := cut(f, s.log, from.Offset, s.end, chunkSize)
	if err != nil {
		return Chunk{}, false, err
	}
	data := make([]byte, stop-from.Offset)
	if _, err := f.ReadAt(data, from.Offset); err != nil {
		return Chunk{}, false, err
	}
	// Another process could have restarted the log while it was read.
	if h, ok, err := readHeader(f); err != nil || !ok || h.salt != s.log.salt {
		return Chunk{}, false, ErrResync
	}
	return Chunk{From: from, Data: data}, true, nil
}

// Snapshot writes a full copy to w and returns the position it stands at.
// Writes go on; the log is not folded into the database meanwhile.
func (s *Source) Snapshot(ctx context.Context, w io.Writer) (Position, error) {
	s.copying.RLock()
	defer s.copying.RUnlock()

	s.mu.Lock()
	err := s.refresh()
	at := Position{s.gen, s.end}
	var db *os.File
	var before os.FileInfo
	if err == nil {
		db, before, err = s.database()
	}
	s.mu.Unlock()
	if err != nil {
		return Position{}, err
	}

	if err := binary.Write(w, binary.BigEndian, before.Size()); err != nil {
		return Position{}, err
	}
	if _, err := io.Copy(w, contextReader{ctx, io.NewSectionReader(db, 0, before.Size())}); err != nil {
		return Position{}, err
	}
	if at.Offset > 0 {
		f, err := os.Open(s.path + "-wal")
		if err != nil {
			return Position{}, ErrResync
		}
		defer f.Close()
		if _, err := io.CopyN(w, contextReader{ctx, f}, at.Offset); err != nil {
			return Position{}, err
		}
	}

	// Another process folding the log in meanwhile would mix the copy.
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refresh(); err != nil {
		return Position{}, err
	}
	_, after, err := s.database()
	if err != nil {
		return Position{}, err
	}
	if s.gen != at.Generation || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return Position{}, ErrResync
	}
	return at, nil
}

// Due says whether the log should be folded into the database.
func (s *Source) Due(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refresh() != nil || s.end == 0 {
		return false
	}
	return s.end >= s.At || now.Sub(s.last) >= s.Every
}

// Checkpoint folds the log into the database. acked is the position every
// connected standby has: End() when there is none.
func (s *Source) Checkpoint(ctx context.Context, acked Position) error {
	if !s.copying.TryLock() {
		return ErrBusy
	}
	defer s.copying.Unlock()

	// Holding the only writer keeps this process from writing meanwhile.
	conn, err := s.st.W.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refresh(); err != nil {
		return err
	}
	if s.end == 0 {
		s.last = time.Now()
		return nil
	}
	if acked != (Position{s.gen, s.end}) {
		lag := s.end
		if acked.Generation == s.gen {
			lag -= acked.Offset
		}
		if lag <= s.DropAt {
			return ErrBehind
		}
	}

	// Writes wait while it waits for readers, so it doesn't wait long.
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout=1000"); err != nil {
		return err
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "PRAGMA busy_timeout=5000") }()
	var busy, frames, done int64
	if err := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &done); err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	if busy != 0 {
		if frames == done && frames == (s.end-walHeader)/s.log.frame() {
			sum, err := s.hash()
			if err != nil {
				return err
			}
			s.folded = &sum
		}
		return ErrBusy
	}
	end, salt := s.end, s.log.salt[0]
	sum, err := s.hash()
	s.forget()
	s.last = time.Now()
	if err != nil {
		return err
	}
	s.prev, s.expect = &closed{end, sum}, salt+1
	return nil
}

func (s *Source) hash() ([32]byte, error) {
	db, info, err := s.database()
	if err != nil {
		return [32]byte{}, err
	}
	return hashOf(io.NewSectionReader(db, 0, info.Size()))
}

func hashOf(r io.Reader) ([32]byte, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return [32]byte{}, err
	}
	return [32]byte(h.Sum(nil)), nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
