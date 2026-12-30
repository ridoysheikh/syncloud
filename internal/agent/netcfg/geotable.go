package netcfg

// The location table (Phase 30e) is megabytes, so it comes in pieces and is
// kept on disk as "<month>\n<table>".

import (
	"bytes"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/geodns"
)

const (
	geoFile = "geotable.bin"
	// maxGeoTable bounds what pieces can add up to.
	maxGeoTable = 64 << 20
)

type geoTable struct {
	version string
	table   *geodns.Table
}

// geoParts is a table on its way.
type geoParts struct {
	version string
	next    uint32
	data    []byte
}

// SubmitGeoTable takes one piece; the last one installs and saves the table.
func (m *Manager) SubmitGeoTable(p *agentv1.GeoTable) {
	if !m.enabled {
		return
	}
	m.geoMu.Lock()
	defer m.geoMu.Unlock()
	in := &m.geoParts
	if p.GetPart() == 0 {
		*in = geoParts{version: p.GetVersion()}
	}
	if in.version == "" || p.GetVersion() != in.version || p.GetPart() != in.next || len(in.data)+len(p.GetData()) > maxGeoTable {
		*in = geoParts{} // pieces of different tables: the next send starts over
		return
	}
	in.data = append(in.data, p.GetData()...)
	in.next++
	if in.next < p.GetParts() {
		return
	}
	version, data := in.version, in.data
	*in = geoParts{}
	if err := m.installGeoTable(version, data); err != nil {
		m.log.Warn("location table", "err", err)
		return
	}
	path := filepath.Join(m.dataDir, geoFile)
	if err := os.WriteFile(path+".tmp", append([]byte(version+"\n"), data...), 0o600); err != nil {
		m.log.Warn("save the location table", "err", err)
		return
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		m.log.Warn("save the location table", "err", err)
	}
}

func (m *Manager) installGeoTable(version string, data []byte) error {
	table, err := geodns.ParseTable(data)
	if err != nil {
		return err
	}
	m.table.Store(&geoTable{version: version, table: table})
	return nil
}

func (m *Manager) restoreGeoTable() error {
	b, err := os.ReadFile(filepath.Join(m.dataDir, geoFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	version, data, ok := bytes.Cut(b, []byte("\n"))
	if !ok {
		return errors.New("the saved location table is damaged")
	}
	return m.installGeoTable(string(version), data)
}

// GeoTableVersion is the month of the table held ("" none).
func (m *Manager) GeoTableVersion() string {
	if t := m.table.Load(); t != nil {
		return t.version
	}
	return ""
}

func (m *Manager) locate(a netip.Addr) (geodns.Location, bool) {
	if t := m.table.Load(); t != nil {
		return t.table.Locate(a)
	}
	return geodns.Location{}, false
}

// Measured round-trip times are kept beside the table.
const timesFile = "times.pb"

// maxTimesFile bounds the saved times.
const maxTimesFile = 32 << 20

// SubmitMeasuredTimes replaces the measured times and saves them.
func (m *Manager) SubmitMeasuredTimes(t *agentv1.MeasuredTimes) {
	if !m.enabled {
		return
	}
	m.geoMu.Lock()
	defer m.geoMu.Unlock()
	m.installTimes(t)
	b, err := proto.Marshal(t)
	if err != nil || len(b) > maxTimesFile {
		m.log.Warn("save the measured times", "bytes", len(b), "err", err)
		return
	}
	path := filepath.Join(m.dataDir, timesFile)
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		m.log.Warn("save the measured times", "err", err)
		return
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		m.log.Warn("save the measured times", "err", err)
	}
}

func (m *Manager) installTimes(t *agentv1.MeasuredTimes) {
	out := make([]geodns.Measured, 0, len(t.GetTimes()))
	for _, v := range t.GetTimes() {
		if area, err := netip.ParsePrefix(v.GetArea()); err == nil {
			out = append(out, geodns.Measured{Area: area.Masked(), Region: v.GetRegion(), Ms: v.GetMs()})
		}
	}
	m.geo.UpdateTimes(geodns.NewTimes(out))
}

func (m *Manager) restoreTimes() error {
	b, err := os.ReadFile(filepath.Join(m.dataDir, timesFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var t agentv1.MeasuredTimes
	if err := proto.Unmarshal(b, &t); err != nil {
		return err
	}
	m.installTimes(&t)
	return nil
}
