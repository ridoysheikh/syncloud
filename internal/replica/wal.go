// The write-ahead log format of SQLite, as far as copying it needs:
// https://www.sqlite.org/fileformat.html#walformat

package replica

import (
	"encoding/binary"
	"errors"
	"io"
)

const (
	walHeader   = 32
	frameHeader = 24
	walMagic    = 0x377f0682 // the low bit selects big-endian checksums
)

// header is the start of a log. Its salts change each time the log restarts.
type header struct {
	order    binary.ByteOrder
	pageSize int64
	salt     [2]uint32
	check    [2]uint32
}

func (h header) frame() int64 { return frameHeader + h.pageSize }

// checksum continues SQLite's running checksum over b.
func checksum(order binary.ByteOrder, s [2]uint32, b []byte) [2]uint32 {
	for i := 0; i+8 <= len(b); i += 8 {
		s[0] += order.Uint32(b[i:]) + s[1]
		s[1] += order.Uint32(b[i+4:]) + s[0]
	}
	return s
}

func stored(b []byte) [2]uint32 {
	return [2]uint32{binary.BigEndian.Uint32(b), binary.BigEndian.Uint32(b[4:])}
}

// readHeader reports false for a log that has no complete header.
func readHeader(f io.ReaderAt) (header, bool, error) {
	b := make([]byte, walHeader)
	if _, err := f.ReadAt(b, 0); err != nil {
		if errors.Is(err, io.EOF) {
			return header{}, false, nil
		}
		return header{}, false, err
	}
	magic := binary.BigEndian.Uint32(b)
	if magic&^1 != walMagic {
		return header{}, false, nil
	}
	h := header{order: binary.LittleEndian, pageSize: int64(binary.BigEndian.Uint32(b[8:])), salt: stored(b[16:])}
	if magic&1 == 1 {
		h.order = binary.BigEndian
	}
	if h.pageSize == 1 {
		h.pageSize = 65536
	}
	h.check = checksum(h.order, [2]uint32{}, b[:24])
	return h, h.check == stored(b[24:]), nil
}

// committed returns the offset just after the last whole committed
// transaction at or after from, or from when there is none. from is 0 or
// such an offset.
func committed(f io.ReaderAt, h header, from int64) (int64, error) {
	off, sum := from, h.check
	if off == 0 {
		off = walHeader
	} else if off > walHeader {
		last := make([]byte, frameHeader)
		if _, err := f.ReadAt(last, off-h.frame()); err != nil {
			return from, err
		}
		sum = stored(last[16:])
	}
	end := from
	frame := make([]byte, h.frame())
	for ; ; off += h.frame() {
		if _, err := f.ReadAt(frame, off); err != nil {
			if errors.Is(err, io.EOF) {
				return end, nil
			}
			return end, err
		}
		if stored(frame[8:]) != h.salt {
			return end, nil // left over from an earlier life of the log
		}
		sum = checksum(h.order, sum, frame[:8])
		sum = checksum(h.order, sum, frame[frameHeader:])
		if sum != stored(frame[16:]) {
			return end, nil // still being written
		}
		if binary.BigEndian.Uint32(frame[4:]) != 0 {
			end = off + h.frame()
		}
	}
}

// cut picks where a chunk that starts at from stops: the last commit within
// limit bytes, or the first one after it.
func cut(f io.ReaderAt, h header, from, end, limit int64) (int64, error) {
	if end-from <= limit {
		return end, nil
	}
	off := max(from, walHeader)
	stop := from
	b := make([]byte, 8)
	for ; off < end; off += h.frame() {
		if _, err := f.ReadAt(b, off); err != nil {
			return from, err
		}
		if binary.BigEndian.Uint32(b[4:]) == 0 {
			continue
		}
		next := off + h.frame()
		if next-from > limit && stop > from {
			return stop, nil
		}
		stop = next
		if next-from > limit {
			return stop, nil
		}
	}
	return end, nil
}
