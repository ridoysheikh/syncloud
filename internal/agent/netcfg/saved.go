package netcfg

// The node keeps its network on disk so that a reboot while the controller is
// away leaves it working (Phase 30a): the peers, the service addresses and DNS
// names, the confirmed firewall, and which address each task had.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

const (
	savedFile = "network.saved"
	saveEvery = 5 * time.Second
)

// savedMagic starts the file; a checksum follows it. A cut-off protobuf message
// often still parses, and would apply a network with peers missing.
var savedMagic = []byte("syncloud-network-1\n")

// SetConnected records whether a controller session is open.
func (m *Manager) SetConnected(on bool) {
	m.mu.Lock()
	if m.connected && !on {
		m.disconnectedAt = time.Now()
	}
	m.connected = on
	if on {
		m.copyFails = nil
	}
	m.mu.Unlock()
}

// EdgeUpstream is the controller's URL on the private network ("" until the
// controller has sent it).
func (m *Manager) EdgeUpstream() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.latest.GetEdgeUpstream()
}

// Connected reports whether a controller session is open.
func (m *Manager) Connected() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connected
}

// SavedTaskIPs is the address each task had when last seen with the controller.
func (m *Manager) SavedTaskIPs() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.taskIPs)
}

// saveTick notes the tasks' addresses and saves. Without the controller nothing
// changes: after a reboot the containers are down, and noting that would forget
// what has to come back.
func (m *Manager) saveTick(ctx context.Context) {
	m.mu.Lock()
	connected := m.connected
	m.mu.Unlock()
	if !connected {
		return
	}
	if m.docker != nil {
		ips, err := m.runningTaskIPs(ctx)
		if err != nil {
			m.log.Debug("list task addresses", "err", err)
		} else {
			m.mu.Lock()
			m.taskIPs = ips
			m.mu.Unlock()
		}
	}
	if err := m.save(); err != nil {
		m.log.Warn("save network", "err", err)
	}
}

func (m *Manager) runningTaskIPs(ctx context.Context) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list, err := m.docker.List(ctx, "syncloud.managed=true")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, c := range list {
		id := c.Labels["syncloud.task_id"]
		if id == "" || c.State != "running" || c.NetworkSettings == nil {
			continue
		}
		if n, ok := c.NetworkSettings.Networks[Network]; ok && n.IPAddress != "" {
			out[id] = n.IPAddress
		}
	}
	return out, nil
}

// save writes the confirmed state; a no-op when unchanged.
func (m *Manager) save() error {
	if !m.enabled {
		return nil
	}
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.mu.Lock()
	s := &agentv1.SavedNetwork{Network: m.latest, Discovery: m.discovery, TaskIps: maps.Clone(m.taskIPs)}
	if m.zones.GetServe() {
		s.DnsZones = m.zones
	}
	confirmed := m.confirmedFW
	m.mu.Unlock()
	if s.Network == nil {
		return nil
	}
	// Never keep a firewall the controller has not confirmed: restored, it
	// could shut the controller out for good.
	if fw := s.Network.GetFirewall(); fw.GetConfirmTimeoutSeconds() > 0 && !proto.Equal(fw, confirmed) {
		if confirmed == nil {
			return nil
		}
		s.Network = proto.Clone(s.Network).(*agentv1.NetworkConfig)
		s.Network.Firewall = confirmed
	}
	body, err := proto.MarshalOptions{Deterministic: true}.Marshal(s)
	if err != nil {
		return err
	}
	if bytes.Equal(body, m.lastSaved) {
		return nil
	}
	sum := sha256.Sum256(body)
	file := append(append(append([]byte{}, savedMagic...), sum[:]...), body...)
	path := filepath.Join(m.dataDir, savedFile)
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(file); err == nil {
		err = f.Sync() // a power cut must not leave an empty file
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	m.lastSaved = body
	return nil
}

// restore loads the saved state as the latest configuration, already confirmed.
func (m *Manager) restore() error {
	b, err := os.ReadFile(filepath.Join(m.dataDir, savedFile))
	if err != nil {
		return err
	}
	rest, ok := bytes.CutPrefix(b, savedMagic)
	if !ok || len(rest) < sha256.Size {
		return errors.New("not a saved network of this version")
	}
	body := rest[sha256.Size:]
	if sum := sha256.Sum256(body); !bytes.Equal(sum[:], rest[:sha256.Size]) {
		return errors.New("the saved network is damaged")
	}
	var s agentv1.SavedNetwork
	if err := proto.Unmarshal(body, &s); err != nil {
		return fmt.Errorf("parse saved network: %w", err)
	}
	if s.Network.GetNodeAddress() == "" {
		return errors.New("the saved network is empty")
	}
	if s.Discovery != nil {
		m.SubmitDiscovery(s.Discovery)
	}
	m.mu.Lock()
	m.latest, m.confirmedFW, m.taskIPs = s.Network, s.Network.Firewall, s.TaskIps
	m.zones = s.DnsZones
	m.lastSaved = body
	m.mu.Unlock()
	select {
	case m.kick <- struct{}{}:
	default:
	}
	return nil
}
