package geodns

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"slices"
)

// Location is a place on the globe.
type Location struct{ Lat, Lon float64 }

// The table says where a network is, to the nearest cell of cellSize degrees:
// enough to tell which region is closer, and small enough to send to every
// name server. It is a sorted list of where each run of addresses with the
// same cell starts.
const (
	cellSize = 2
	lonCells = 360/cellSize + 1
	// noCell marks addresses nothing is known about.
	noCell = math.MaxUint16
	// maxEntries bounds what a damaged or hostile table can make us read.
	maxEntries = 20_000_000
)

var tableMagic = []byte("syncloud-geo-1\n")

// runs are where each run starts and its cell, in two slices: millions of
// them are held, and a struct of both would take twice the memory.
type runs[K uint32 | uint64] struct {
	start []K
	cell  []uint16
}

// push starts a run unless the one before has the same cell.
func (r *runs[K]) push(start K, cell uint16) {
	if n := len(r.start); n > 0 && r.start[n-1] == start {
		r.start, r.cell = r.start[:n-1], r.cell[:n-1]
	}
	if n := len(r.cell); n > 0 && r.cell[n-1] == cell {
		return
	}
	r.start, r.cell = append(r.start, start), append(r.cell, cell)
}

// at is the cell of the run k falls in.
func (r *runs[K]) at(k K) uint16 {
	i, found := slices.BinarySearch(r.start, k)
	if !found {
		i--
	}
	if i < 0 {
		return noCell
	}
	return r.cell[i]
}

// Table locates addresses. IPv4 runs start at an address, IPv6 ones at the
// first 64 bits of one (no operator is delegated less).
type Table struct {
	v4 runs[uint32]
	v6 runs[uint64]
}

// Builder makes a Table from ranges given in ascending order.
type Builder struct {
	t    Table
	end4 uint64 // first address after the last range (0: none yet)
	end6 uint64
}

func cellOf(l Location) uint16 {
	if l.Lat < -90 || l.Lat > 90 || l.Lon < -180 || l.Lon > 180 || math.IsNaN(l.Lat) || math.IsNaN(l.Lon) {
		return noCell
	}
	lat := int(math.Round((l.Lat + 90) / cellSize))
	lon := int(math.Round((l.Lon + 180) / cellSize))
	return uint16(lat*lonCells + lon)
}

func centre(cell uint16) Location {
	return Location{Lat: float64(int(cell)/lonCells*cellSize - 90), Lon: float64(int(cell)%lonCells*cellSize - 180)}
}

func key(a netip.Addr) uint64 {
	if a.Is4() {
		b := a.As4()
		return uint64(binary.BigEndian.Uint32(b[:]))
	}
	b := a.As16()
	return binary.BigEndian.Uint64(b[:8])
}

// Add puts the range from..to at a place. Ranges come in ascending order.
func (b *Builder) Add(from, to netip.Addr, at Location) error {
	from, to = from.Unmap(), to.Unmap()
	if from.Is4() != to.Is4() || to.Less(from) {
		return fmt.Errorf("not a range: %s to %s", from, to)
	}
	end, last := &b.end4, uint64(math.MaxUint32)
	if from.Is6() {
		end, last = &b.end6, math.MaxUint64
	}
	start, stop := key(from), key(to)
	if start < *end {
		// IPv6 ranges inside one /64 share a key: the first one stands.
		if from.Is6() && start == *end-1 {
			return nil
		}
		return fmt.Errorf("ranges are not in order at %s", from)
	}
	push := func(k uint64, cell uint16) {
		if from.Is4() {
			b.t.v4.push(uint32(k), cell)
		} else {
			b.t.v6.push(k, cell)
		}
	}
	if *end > 0 && start > *end {
		push(*end, noCell)
	}
	push(start, cellOf(at))
	if stop == last {
		*end = last // nothing can follow
		return nil
	}
	*end = stop + 1
	return nil
}

// Table closes the last runs and returns the table; the Builder is done with.
func (b *Builder) Table() *Table {
	if b.end4 > 0 && b.end4 < math.MaxUint32 {
		b.t.v4.push(uint32(b.end4), noCell)
	}
	if b.end6 > 0 && b.end6 < math.MaxUint64 {
		b.t.v6.push(b.end6, noCell)
	}
	return &b.t
}

// Entries is how many runs the table holds.
func (t *Table) Entries() int { return len(t.v4.start) + len(t.v6.start) }

// Locate is where an address is, if the table knows.
func (t *Table) Locate(a netip.Addr) (Location, bool) {
	a = a.Unmap()
	var cell uint16
	if a.Is4() {
		cell = t.v4.at(uint32(key(a)))
	} else {
		cell = t.v6.at(key(a))
	}
	if cell == noCell {
		return Location{}, false
	}
	return centre(cell), true
}

// Marshal packs the table, gzipped: for each family a count, the starts and
// then the cells.
func (t *Table) Marshal() []byte {
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	_, _ = gz.Write(tableMagic)
	write := func(data ...any) {
		for _, d := range data {
			_ = binary.Write(gz, binary.BigEndian, d) // into memory
		}
	}
	write(uint32(len(t.v4.start)), t.v4.start, t.v4.cell)
	write(uint32(len(t.v6.start)), t.v6.start, t.v6.cell)
	_ = gz.Close()
	return out.Bytes()
}

// ParseTable reads what Marshal wrote.
func ParseTable(raw []byte) (*Table, error) {
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("location table: %w", err)
	}
	magic := make([]byte, len(tableMagic))
	if _, err := io.ReadFull(gz, magic); err != nil || !bytes.Equal(magic, tableMagic) {
		return nil, errors.New("not a location table of this version")
	}
	var t Table
	if t.v4, err = readRuns[uint32](gz); err != nil {
		return nil, fmt.Errorf("location table: %w", err)
	}
	if t.v6, err = readRuns[uint64](gz); err != nil {
		return nil, fmt.Errorf("location table: %w", err)
	}
	// Reading to the end checks gzip's checksum.
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return nil, fmt.Errorf("location table: %w", err)
	}
	return &t, nil
}

func readRuns[K uint32 | uint64](r io.Reader) (out runs[K], err error) {
	var n uint32
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return out, err
	}
	if n > maxEntries {
		return out, fmt.Errorf("too many entries: %d", n)
	}
	out.start, out.cell = make([]K, n), make([]uint16, n)
	if err := binary.Read(r, binary.BigEndian, out.start); err != nil {
		return out, err
	}
	return out, binary.Read(r, binary.BigEndian, out.cell)
}
