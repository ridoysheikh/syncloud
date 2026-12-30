// What raft needs on disk. It carries no cluster data: the log holds only
// the membership and one entry per term.

package ha

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/hashicorp/raft"
)

// diskStore is raft's log and stable store in one small file. A node that
// forgot its vote after a restart could vote twice, so every change is synced.
type diskStore struct {
	mu   sync.Mutex
	path string
	data struct {
		Logs map[uint64]raft.Log `json:"logs"`
		KV   map[string][]byte   `json:"kv"`
		Ints map[string]uint64   `json:"ints"`
	}
}

func openStore(dir string) (*diskStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &diskStore{path: filepath.Join(dir, "raft.json")}
	b, err := os.ReadFile(s.path)
	if err == nil {
		err = json.Unmarshal(b, &s.data)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if s.data.Logs == nil {
		s.data.Logs = map[uint64]raft.Log{}
	}
	if s.data.KV == nil {
		s.data.KV = map[string][]byte{}
	}
	if s.data.Ints == nil {
		s.data.Ints = map[string]uint64{}
	}
	return s, err
}

// save writes the file. s.mu is held.
func (s *diskStore) save() error {
	b, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(s.path+".tmp", s.path)
}

func (s *diskStore) bound(better func(a, b uint64) bool) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out uint64
	for i := range s.data.Logs {
		if out == 0 || better(i, out) {
			out = i
		}
	}
	return out
}

func (s *diskStore) FirstIndex() (uint64, error) {
	return s.bound(func(a, b uint64) bool { return a < b }), nil
}

func (s *diskStore) LastIndex() (uint64, error) {
	return s.bound(func(a, b uint64) bool { return a > b }), nil
}

func (s *diskStore) GetLog(index uint64, out *raft.Log) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.data.Logs[index]
	if !ok {
		return raft.ErrLogNotFound
	}
	*out = l
	return nil
}

func (s *diskStore) StoreLog(l *raft.Log) error { return s.StoreLogs([]*raft.Log{l}) }

func (s *diskStore) StoreLogs(logs []*raft.Log) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range logs {
		s.data.Logs[l.Index] = *l
	}
	return s.save()
}

func (s *diskStore) DeleteRange(min, max uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Logs {
		if i >= min && i <= max {
			delete(s.data.Logs, i)
		}
	}
	return s.save()
}

func (s *diskStore) Set(key, val []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.KV[string(key)] = val
	return s.save()
}

// errNotFound has the text raft looks for.
var errNotFound = errors.New("not found")

func (s *diskStore) Get(key []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data.KV[string(key)]
	if !ok {
		return nil, errNotFound
	}
	return v, nil
}

func (s *diskStore) SetUint64(key []byte, val uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.Ints[string(key)] = val
	return s.save()
}

func (s *diskStore) GetUint64(key []byte) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data.Ints[string(key)]
	if !ok {
		return 0, errNotFound
	}
	return v, nil
}

// noState is raft's state machine: there is nothing to apply.
type noState struct{}

func (noState) Apply(*raft.Log) any                 { return nil }
func (noState) Snapshot() (raft.FSMSnapshot, error) { return noState{}, nil }
func (noState) Restore(r io.ReadCloser) error       { return r.Close() }
func (noState) Persist(sink raft.SnapshotSink) error {
	return sink.Close()
}
func (noState) Release() {}
