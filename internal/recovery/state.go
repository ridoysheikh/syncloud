// Package recovery rebuilds a cluster on a new server from its recovery
// storage (Phase 29c).
package recovery

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ridoysheikh/syncloud/internal/move"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// SettingState is where the recovery's progress is kept.
const SettingState = "recovery.state"

// Item states.
const (
	ItemWaiting    = "waiting"
	ItemRecovering = "recovering"
	ItemVerifying  = "verifying"
	ItemDone       = "done"
	ItemFailed     = "failed"
	// ItemLost: the storage holds nothing to bring it back from.
	ItemLost = "lost"
)

// State is a recovery and how far it got. It survives restarts.
type State struct {
	ID string `json:"id"`
	// Active until everything is recovered; a drill stays active.
	Active     bool       `json:"active"`
	Drill      bool       `json:"drill,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	// Source is the folder or file recovered from.
	Source     string    `json:"source"`
	OldAddress string    `json:"oldAddress,omitempty"`
	NewAddress string    `json:"newAddress,omitempty"`
	BackupAt   time.Time `json:"backupAt"` // when the restored backup was made
	Phase      string    `json:"phase"`
	// OldIP and NewIP are the controller's public addresses.
	OldIP       string    `json:"oldIp,omitempty"`
	NewIP       string    `json:"newIp,omitempty"`
	AddressedAt time.Time `json:"addressedAt,omitzero"` // when the new address was published
	// Problem is what stops the recovery as a whole, if anything.
	Problem string `json:"problem,omitempty"`
	// DNSDone, the records moved, and what a person has to change by hand.
	DNSDone    bool       `json:"dnsDone,omitempty"`
	DNSTries   int        `json:"dnsTries,omitempty"`
	DNSRetryAt *time.Time `json:"dnsRetryAt,omitempty"`
	DNSChanged []string   `json:"dnsChanged,omitempty"`
	Manual     []string   `json:"manual,omitempty"`
	Items      []Item     `json:"items,omitempty"`
	// Move: this server is taking over from a controller that is still there
	// (Phase 29d). It is a drill until what moved is verified.
	Move *Move `json:"move,omitempty"`
}

// Move is the planned move a recovery carries out.
type Move struct {
	// From is the old controller; Pin its certificate's key while it is
	// self-signed.
	From string `json:"from"`
	Pin  string `json:"pin,omitempty"`
	// Token is the move token, sealed with the master key. Receiver is what
	// this server is to the old one.
	Token    string `json:"token,omitempty"`
	Receiver string `json:"receiver"`
	// AllowHTTP: the old controller is reached without TLS (a private
	// network, asked for with SYNCLOUD_MOVE_ALLOW_HTTP).
	AllowHTTP bool         `json:"allowHttp,omitempty"`
	Finals    []move.Final `json:"finals,omitempty"`
	// Copied are the databases whose data was copied here ahead of the
	// switch, and how far each copy got.
	Copied map[string]string `json:"copied,omitempty"`
	// SwitchedAt: the old controller handed the cluster over.
	SwitchedAt *time.Time `json:"switchedAt,omitempty"`
	// Cancelled: the move was cancelled there; nothing more is done here.
	Cancelled bool `json:"cancelled,omitempty"`
}

const moveTokenAAD = "recovery.move.token"

// MoveToken reads a move's token.
func MoveToken(box *secrets.Box, m *Move) (string, error) {
	sealed, err := base64.StdEncoding.DecodeString(m.Token)
	if err != nil {
		return "", fmt.Errorf("read the move token: %w", err)
	}
	b, err := box.Open(sealed, []byte(moveTokenAAD))
	if err != nil {
		return "", fmt.Errorf("read the move token: %w", err)
	}
	return string(b), nil
}

// Item is one thing being recovered.
type Item struct {
	Kind        string     `json:"kind"`
	ID          string     `json:"id,omitempty"`
	Name        string     `json:"name"`
	State       string     `json:"state"`
	Detail      string     `json:"detail,omitempty"`
	Attempts    int        `json:"attempts,omitempty"`
	RetryAt     *time.Time `json:"retryAt,omitempty"`
	RecoveredTo *time.Time `json:"recoveredTo,omitempty"`
	TargetTime  *time.Time `json:"targetTime,omitempty"`
	// Action and Since are the runner's notes: how the item is brought back,
	// and since when.
	Action string `json:"action,omitempty"`
	// Note is kept with the outcome: what the person should know about it.
	Note  string     `json:"note,omitempty"`
	Since *time.Time `json:"since,omitempty"`
}

// LoadState reads the recovery state; ok is false when there never was one.
func LoadState(ctx context.Context, st *store.Store) (State, bool, error) {
	var s State
	raw, ok, err := st.GetSetting(ctx, SettingState)
	if err != nil || !ok {
		return s, false, err
	}
	err = json.Unmarshal([]byte(raw), &s)
	return s, err == nil, err
}

// SaveState stores it.
func SaveState(ctx context.Context, st *store.Store, s State) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return st.SetSetting(ctx, SettingState, string(b))
}
