package agent

import (
	"crypto/tls"
	"crypto/x509"
)

// Identity is who this server is in the cluster. A standby controller on the
// same server uses it to talk to the others.
type Identity struct {
	NodeID string
	// Gateways are the addresses the agent reaches the leader at.
	Gateways []string
	roots    *x509.CertPool
	dir      string
}

// ReadIdentity reads what the agent in dataDir saved when it joined.
func ReadIdentity(dataDir string) (Identity, error) {
	st, cfg, _, err := loadState(dataDir)
	if err != nil {
		return Identity{}, err
	}
	id := Identity{NodeID: st.NodeID, roots: cfg.RootCAs, dir: dataDir}
	for _, e := range st.endpoints() {
		id.Gateways = append(id.Gateways, e.Address)
	}
	return id, nil
}

// Roots is the cluster's certificate authority.
func (i Identity) Roots() *x509.CertPool { return i.roots }

// Certificate is the node's certificate as it is now: the agent renews it.
func (i Identity) Certificate() (*tls.Certificate, error) {
	cert, err := loadNodeCert(i.dir)
	return &cert, err
}
