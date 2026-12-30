package ha

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// ClusterFile is the voters, copied from the leader.
const ClusterFile = "controllers.json"

const (
	localFile   = "ha.json" // this server's own role, never copied
	clusterFile = ClusterFile
)

// Local is this server's own part among the controllers. A server without it
// is the only controller.
type Local struct {
	Self     string `json:"self"` // node ID
	AgentDir string `json:"agentDir"`
	// Leads says this server leads, or did when it last ran.
	Leads bool `json:"leads"`
	// Takeover is the person's order to lead instead of a lost controller.
	Takeover bool `json:"takeover,omitempty"`
}

// Voter is one controller or witness as the others reach it.
type Voter struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Role    Role   `json:"role"`
	Addr    string `json:"addr"`    // election, on the private network
	Gateway string `json:"gateway"` // the leader's gateway, on the private network
}

// Cluster is the leader's list of voters.
type Cluster struct {
	Epoch  uint64  `json:"epoch"`
	Leader string  `json:"leader"` // node name
	Voters []Voter `json:"voters"`
	// Schema is the leader's database version: a controller with an older
	// release does not lead on it.
	Schema int64 `json:"schema,omitempty"`
}

func (c Cluster) Peers() []Peer {
	out := make([]Peer, len(c.Voters))
	for i, v := range c.Voters {
		out[i] = Peer{ID: v.ID, Addr: v.Addr, Role: v.Role}
	}
	return out
}

func (c Cluster) Voter(id string) (Voter, bool) {
	for _, v := range c.Voters {
		if v.ID == id {
			return v, true
		}
	}
	return Voter{}, false
}

// Membership changes when the voters do: each membership elects on its own,
// with its own stored votes.
func (c Cluster) Membership() string {
	b, _ := json.Marshal(c.Peers())
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// Dir is where this membership's votes are kept.
func (c Cluster) Dir(dataDir string) string { return filepath.Join(dataDir, "ha", c.Membership()) }

// ReadLocal returns nil for a server that is the only controller.
func ReadLocal(dataDir string) (*Local, error) { return read[Local](dataDir, localFile) }

func WriteLocal(dataDir string, l Local) error { return write(dataDir, localFile, l) }

// ReadCluster returns nil when no list has arrived yet.
func ReadCluster(dataDir string) (*Cluster, error) { return read[Cluster](dataDir, clusterFile) }

func WriteCluster(dataDir string, c Cluster) error { return write(dataDir, clusterFile, c) }

// Copy says what a controller's data directory holds of the cluster's
// database: whose data it is and how far it goes.
type Copy struct {
	Epoch    uint64    `json:"epoch"` // of the leader the data comes from
	Position Position  `json:"position"`
	Synced   time.Time `json:"synced"` // when it was last in step
	// Led says it is this controller's own data, from when it led.
	Led bool `json:"led,omitempty"`
	// Partial is set while a new copy replaces the old one.
	Partial bool `json:"partial,omitempty"`
}

const copyFile = "copy.json"

// ReadCopy returns nil when there is none.
func ReadCopy(dataDir string) (*Copy, error) { return read[Copy](dataDir, copyFile) }

func WriteCopy(dataDir string, c Copy) error { return write(dataDir, copyFile, c) }

func read[T any](dir, name string) (*T, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := new(T)
	return out, json.Unmarshal(b, out)
}

func write(dir, name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+name+".tmp")
	// On disk before it replaces the old one: a power cut must not leave an
	// empty file, which would stop the controller.
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, name))
}
