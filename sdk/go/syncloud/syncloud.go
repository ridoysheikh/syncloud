// Package syncloud is the Go SDK for the SynCloud API.
package syncloud

import "github.com/ridoysheikh/syncloud/internal/client"

type (
	Client      = client.Client
	Credentials = client.Credentials
	Error       = client.Error
)

// HeaderSessionToken carries temporary credentials' session token.
const HeaderSessionToken = client.HeaderSessionToken

// New returns a client for an endpoint such as https://203-0-113-10.sslip.io.
func New(endpoint string, creds Credentials) (*Client, error) { return client.New(endpoint, creds) }
