// Package ctladdr is the signed file in the recovery storage that says where
// the controller is (Phase 29c). A controller recovered on another server
// writes it; agents that cannot reach their controller read it through a
// temporary link and move only for a newer one signed by their cluster's CA.
package ctladdr

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ridoysheikh/syncloud/internal/pki"
)

// Endpoint is one way to reach the agent gateway.
type Endpoint struct {
	Address    string `json:"address"`
	ServerName string `json:"serverName,omitempty"`
}

// Address says where the controller is.
type Address struct {
	ClusterID string `json:"clusterId"`
	// Epoch counts takeovers; with IssuedAt it orders the files.
	Epoch      int        `json:"epoch"`
	IssuedAt   time.Time  `json:"issuedAt"`
	Gateways   []Endpoint `json:"gateways"`
	Controller string     `json:"controller,omitempty"`
}

type signed struct {
	Address   json.RawMessage `json:"address"`
	Signature []byte          `json:"signature"`
}

// Seal makes the file, signed by sign (the cluster CA's key).
func Seal(a Address, sign func([]byte) ([]byte, error)) ([]byte, error) {
	body, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	sig, err := sign(body)
	if err != nil {
		return nil, fmt.Errorf("sign the address: %w", err)
	}
	return json.Marshal(signed{Address: body, Signature: sig})
}

// Open reads a file signed by the CA whose certificate is caPEM.
func Open(file, caPEM []byte) (Address, error) {
	var a Address
	var s signed
	if err := json.Unmarshal(file, &s); err != nil {
		return a, fmt.Errorf("the address file is damaged: %w", err)
	}
	if len(s.Address) == 0 || len(s.Signature) == 0 {
		return a, errors.New("the address file is not signed")
	}
	if err := pki.VerifyByCA(caPEM, s.Address, s.Signature); err != nil {
		return a, fmt.Errorf("the address file: %w", err)
	}
	if err := json.Unmarshal(s.Address, &a); err != nil {
		return a, fmt.Errorf("the address file is damaged: %w", err)
	}
	return a, nil
}
