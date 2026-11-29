package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

// Sign signs data with the CA's key.
func (ca *CA) Sign(data []byte) ([]byte, error) {
	sum := sha256.Sum256(data)
	return ca.key.Sign(rand.Reader, sum[:], crypto.SHA256)
}

// VerifyByCA checks that sig is the signature of data by the key of the CA
// whose certificate is caPEM.
func VerifyByCA(caPEM, data, sig []byte) error {
	cert, err := ParseCertPEM(caPEM)
	if err != nil {
		return err
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return errors.New("the CA's key cannot be used to check signatures")
	}
	sum := sha256.Sum256(data)
	if !ecdsa.VerifyASN1(pub, sum[:], sig) {
		return errors.New("the signature is not the cluster's")
	}
	return nil
}
