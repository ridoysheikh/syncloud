package move

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/pki"
)

// Client is the new server's side of the handover.
type Client struct {
	// URL is the old controller's dashboard.
	URL, Token, Receiver string
	// Pin is the old certificate's public key, while it is self-signed.
	Pin       string
	AllowHTTP bool
}

// Status is how far the old controller got.
type Status struct {
	Move    View   `json:"move"`
	Version string `json:"version"`
	// Positions are how far the writes of the databases to copy got, while
	// the move is copying.
	Positions map[string]string `json:"positions,omitempty"`
}

const bundleLimit = 512 << 20

// remoteError is a refusal of the old controller, matching the error it
// stands for.
type remoteError struct {
	message string
	is      error
}

func (e remoteError) Error() string { return e.message }
func (e remoteError) Unwrap() error { return e.is }

// call sends one request. The token goes only to the server asked for, whose
// certificate is checked first: redirects are not followed.
func (c Client) call(ctx context.Context, method, path string, body any) ([]byte, error) {
	u, err := url.Parse(strings.TrimRight(c.URL, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("%q is not the old dashboard's address (https://…)", c.URL)
	}
	if u.Scheme == "http" && !c.AllowHTTP {
		return nil, errors.New("the old controller must be reached over https (on a private network, set SYNCLOUD_MOVE_ALLOW_HTTP=1)")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if c.Pin != "" {
		transport.TLSClientConfig = pki.PinnedTLS(c.Pin)
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var in io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		in = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String()+"/api/v1/cluster-move/handover"+path, in)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Move "+c.Token)
	req.Header.Set("X-Move-Receiver", c.Receiver)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reach the old controller: %w", err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(io.LimitReader(res.Body, bundleLimit+1))
	if err != nil {
		return nil, fmt.Errorf("read the old controller's answer: %w", err)
	}
	if len(out) > bundleLimit {
		return nil, errors.New("the old controller's answer is too large")
	}
	if res.StatusCode == http.StatusOK {
		return out, nil
	}
	var e struct {
		Error struct{ Message string }
	}
	_ = json.Unmarshal(out, &e)
	if e.Error.Message == "" {
		e.Error.Message = fmt.Sprintf("the old controller answered HTTP %d", res.StatusCode)
	}
	if res.StatusCode == http.StatusUnprocessableEntity {
		return nil, &ChecksError{Problems: []string{e.Error.Message}}
	}
	why := remoteError{message: e.Error.Message}
	switch res.StatusCode {
	case http.StatusUnauthorized:
		why.is = ErrToken
	case http.StatusForbidden:
		why.is = ErrOtherServer
	case http.StatusConflict:
		why.is = ErrNotOpen
	}
	return nil, why
}

// Status asks how far the move got.
func (c Client) Status(ctx context.Context) (Status, error) {
	var s Status
	b, err := c.call(ctx, http.MethodGet, "", nil)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

// Backup downloads an encrypted controller backup, made now.
func (c Client) Backup(ctx context.Context) ([]byte, error) {
	return c.call(ctx, http.MethodGet, "/backup", nil)
}

// Copy has the old controller wait while this server copies the databases.
func (c Client) Copy(ctx context.Context, address string) error {
	_, err := c.call(ctx, http.MethodPost, "/copy", map[string]string{"address": address})
	return err
}

// Prepare asks the old controller to stop writes and back up.
func (c Client) Prepare(ctx context.Context, address string) error {
	_, err := c.call(ctx, http.MethodPost, "/prepare", map[string]string{"address": address})
	return err
}

// Commit takes the cluster over.
func (c Client) Commit(ctx context.Context) error {
	_, err := c.call(ctx, http.MethodPost, "/commit", nil)
	return err
}

// Report tells the old controller what this server is doing.
func (c Client) Report(ctx context.Context, step, problem string) error {
	_, err := c.call(ctx, http.MethodPost, "/report", map[string]string{"step": step, "problem": problem})
	return err
}
