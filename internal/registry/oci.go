package registry

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	mediaManifest  = "application/vnd.oci.image.manifest.v1+json"
	mediaIndex     = "application/vnd.oci.image.index.v1+json"
	mediaLayerGzip = "application/vnd.oci.image.layer.v1.tar+gzip"
)

// SystemProject held the platform's own images in the built-in registry (the
// PostgreSQL images of releases up to 1.4.2, which an upgraded cluster still
// has and a rollback needs). No project may take the name, and its images are
// neither expired nor deleted by hand.
const SystemProject = "syncloud-system"

// IsSystemRepo reports a repository of the platform's own images.
func IsSystemRepo(repo string) bool { return strings.HasPrefix(repo, SystemProject+"/") }

// Descriptor points at a blob of an image.
type Descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Platform    map[string]any    `json:"platform,omitempty"`
	URLs        []string          `json:"urls,omitempty"`
}

type ociManifest struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType"`
	Config        Descriptor   `json:"config"`
	Layers        []Descriptor `json:"layers"`
}

type ociIndex struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType,omitempty"`
	Manifests     []Descriptor `json:"manifests"`
}

// send is a push-scoped request with a body (no client timeout: layers are
// hundreds of megabytes; ctx bounds it).
func (b *Browser) send(ctx context.Context, method, path, contentType string, body io.Reader, size int64, repo string) (*http.Response, error) {
	return b.sendAs(ctx, method, path, contentType, body, size, repoAccess(repo, "pull", "push"))
}

// sendAs is send with explicit token access (a cross-repository mount
// needs pull on the source repository too).
func (b *Browser) sendAs(ctx context.Context, method, path, contentType string, body io.Reader, size int64, access []Access) (*http.Response, error) {
	tok, err := b.Issuer.Issue(BrowserSubject, access, time.Now())
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, b.URL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if body != nil {
		req.ContentLength = size
	}
	c := &http.Client{Transport: http.DefaultTransport}
	if b.HTTP != nil && b.HTTP.Transport != nil {
		c.Transport = b.HTTP.Transport
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("registry: %s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return resp, nil
}
