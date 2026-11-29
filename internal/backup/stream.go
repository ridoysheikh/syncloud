package backup

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Encrypted streams for snapshots too large to hold in memory (Phase 29b):
// the data is cut into chunks, each sealed with AES-256-GCM. Each chunk's
// nonce is the stream's random 8-byte prefix plus its number, and its
// additional data is its number and whether it is the last, so a chunk
// that was changed, moved, dropped or cut off is detected.
//
//	"SYNST1\n" | prefix (8) | { length (4, big endian) | sealed chunk }…

const (
	streamMagic = "SYNST1\n"
	// streamChunk is the size of a chunk's plaintext.
	streamChunk = 64 << 10
)

// ErrStreamDamaged means a stream was changed, cut off or opened with the
// wrong key.
var ErrStreamDamaged = errors.New("the snapshot is damaged or the key is wrong")

func streamAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("the key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func chunkNonce(prefix []byte, n uint64) []byte {
	nonce := make([]byte, 12)
	copy(nonce, prefix)
	binary.BigEndian.PutUint32(nonce[8:], uint32(n))
	return nonce
}

func chunkAAD(n uint64, final bool) []byte {
	ad := make([]byte, 9)
	binary.BigEndian.PutUint64(ad, n)
	if final {
		ad[8] = 1
	}
	return ad
}

type sealWriter struct {
	w      io.Writer
	aead   cipher.AEAD
	prefix []byte
	buf    []byte
	n      uint64
	closed bool
}

// NewSealWriter encrypts what is written to it into w; Close writes the
// last chunk, without which the stream does not open.
func NewSealWriter(w io.Writer, key []byte) (io.WriteCloser, error) {
	aead, err := streamAEAD(key)
	if err != nil {
		return nil, err
	}
	prefix := make([]byte, 8)
	if _, err := rand.Read(prefix); err != nil {
		return nil, err
	}
	if _, err := io.WriteString(w, streamMagic); err != nil {
		return nil, err
	}
	if _, err := w.Write(prefix); err != nil {
		return nil, err
	}
	return &sealWriter{w: w, aead: aead, prefix: prefix, buf: make([]byte, 0, streamChunk)}, nil
}

func (s *sealWriter) emit(final bool) error {
	if s.n >= 1<<32 {
		return errors.New("the snapshot is too large")
	}
	out := s.aead.Seal(nil, chunkNonce(s.prefix, s.n), s.buf, chunkAAD(s.n, final))
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(out)))
	if _, err := s.w.Write(l[:]); err != nil {
		return err
	}
	if _, err := s.w.Write(out); err != nil {
		return err
	}
	s.n++
	s.buf = s.buf[:0]
	return nil
}

func (s *sealWriter) Write(p []byte) (int, error) {
	if s.closed {
		return 0, errors.New("write after close")
	}
	written := 0
	for len(p) > 0 {
		k := min(len(p), streamChunk-len(s.buf))
		s.buf = append(s.buf, p[:k]...)
		p, written = p[k:], written+k
		if len(s.buf) == streamChunk {
			if err := s.emit(false); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

func (s *sealWriter) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return s.emit(true)
}

type openReader struct {
	r      *bufio.Reader
	aead   cipher.AEAD
	prefix []byte
	n      uint64
	plain  []byte
	done   bool
}

// NewOpenReader decrypts a stream NewSealWriter wrote. Reads fail with
// ErrStreamDamaged when it was changed, cut off or the key is wrong.
func NewOpenReader(r io.Reader, key []byte) (io.Reader, error) {
	aead, err := streamAEAD(key)
	if err != nil {
		return nil, err
	}
	br := bufio.NewReader(r)
	head := make([]byte, len(streamMagic)+8)
	if _, err := io.ReadFull(br, head); err != nil || string(head[:len(streamMagic)]) != streamMagic {
		return nil, errors.New("not an encrypted SynCloud snapshot")
	}
	return &openReader{r: br, aead: aead, prefix: head[len(streamMagic):]}, nil
}

func (o *openReader) next() error {
	var l [4]byte
	if _, err := io.ReadFull(o.r, l[:]); err != nil {
		return ErrStreamDamaged // ended before the last chunk
	}
	size := binary.BigEndian.Uint32(l[:])
	if size < uint32(o.aead.Overhead()) || size > streamChunk+uint32(o.aead.Overhead()) {
		return ErrStreamDamaged
	}
	sealed := make([]byte, size)
	if _, err := io.ReadFull(o.r, sealed); err != nil {
		return ErrStreamDamaged
	}
	nonce := chunkNonce(o.prefix, o.n)
	plain, err := o.aead.Open(nil, nonce, sealed, chunkAAD(o.n, false))
	if err != nil {
		if plain, err = o.aead.Open(nil, nonce, sealed, chunkAAD(o.n, true)); err != nil {
			return ErrStreamDamaged
		}
		o.done = true
		if _, err := o.r.ReadByte(); err != io.EOF {
			return ErrStreamDamaged // data after the last chunk
		}
	}
	o.n++
	o.plain = plain
	return nil
}

func (o *openReader) Read(p []byte) (int, error) {
	for len(o.plain) == 0 {
		if o.done {
			return 0, io.EOF
		}
		if err := o.next(); err != nil {
			return 0, err
		}
	}
	n := copy(p, o.plain)
	o.plain = o.plain[n:]
	return n, nil
}
