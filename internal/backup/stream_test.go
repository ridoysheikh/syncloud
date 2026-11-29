package backup

import (
	"bytes"
	"crypto/rand"
	"io"
	"testing"
)

func seal(t *testing.T, key, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := NewSealWriter(&buf, key)
	if err != nil {
		t.Fatal(err)
	}
	// Written in odd pieces, so chunking does not follow the writes.
	for len(plain) > 0 {
		n := min(len(plain), 7777)
		if _, err := w.Write(plain[:n]); err != nil {
			t.Fatal(err)
		}
		plain = plain[n:]
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func open(key, sealed []byte) ([]byte, error) {
	r, err := NewOpenReader(bytes.NewReader(sealed), key)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func TestSealStreamRoundTrip(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	for _, n := range []int{0, 1, streamChunk, streamChunk*3 + streamChunk/2} {
		plain := make([]byte, n)
		rand.Read(plain)
		got, err := open(key, seal(t, key, plain))
		if err != nil || !bytes.Equal(got, plain) {
			t.Errorf("%d bytes: got %d, %v", n, len(got), err)
		}
	}
}

func TestSealStreamDetectsDamage(t *testing.T) {
	key, other := make([]byte, 32), make([]byte, 32)
	rand.Read(key)
	rand.Read(other)
	plain := make([]byte, streamChunk*3)
	rand.Read(plain)
	sealed := seal(t, key, plain)
	chunk := 4 + streamChunk + 16 // length, data, tag
	head := len(sealed) - 3*chunk - (4 + 16)
	flipped := bytes.Clone(sealed)
	flipped[head+100] ^= 1
	truncated := sealed[:len(sealed)-(4+16)] // the empty final chunk is gone
	swapped := bytes.Clone(sealed)
	copy(swapped[head:], sealed[head+chunk:head+2*chunk])
	copy(swapped[head+chunk:], sealed[head:head+chunk])
	for name, c := range map[string]struct {
		key, data []byte
	}{
		"a flipped byte": {key, flipped}, "the end cut off": {key, truncated}, "chunks swapped": {key, swapped},
		"the wrong key": {other, sealed}, "data after the end": {key, append(bytes.Clone(sealed), 1, 2, 3)},
	} {
		if _, err := open(c.key, c.data); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
