// Package s3conn is how SynCloud reaches an S3 storage by its address.
package s3conn

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/s3utils"
	"github.com/minio/minio-go/v7/pkg/signer"
)

// Config is a storage's address and keys.
type Config struct {
	URL, Region, AccessKeyID, SecretAccessKey string
	PathStyle                                 bool
}

// ParseURL checks an address and returns it without a trailing slash.
func ParseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the storage URL must be like https://host[:port][/path]")
	}
	return u.Scheme + "://" + u.Host + u.EscapedPath(), nil
}

// New builds a client.
func New(c Config) (*minio.Client, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, err
	}
	lookup := minio.BucketLookupAuto
	if c.PathStyle {
		lookup = minio.BucketLookupPath
	}
	o := &minio.Options{
		Creds: credentials.NewStaticV4(c.AccessKeyID, c.SecretAccessKey, ""), Secure: u.Scheme == "https", Region: c.Region, BucketLookup: lookup,
	}
	if u.Path != "" && u.Path != "/" {
		base, err := minio.DefaultTransport(u.Scheme == "https")
		if err != nil {
			return nil, err
		}
		// Always "secure" to minio: over plain http it would sign uploads chunk
		// by chunk, which cannot be signed again.
		o.Secure, o.Transport = true, &underPath{c: c, scheme: u.Scheme, path: u.Path, base: base}
	}
	return minio.New(u.Host, o)
}

// underPath adds the address's path, which minio takes no part of, and signs
// again: the storage checks the signature against the full path.
type underPath struct {
	c            Config
	scheme, path string
	base         http.RoundTripper
}

func (t *underPath) RoundTrip(r *http.Request) (*http.Response, error) {
	out := r.Clone(r.Context())
	out.URL.Scheme = t.scheme
	addPath(out.URL, t.path)
	if region := signedRegion(r.Header.Get("Authorization")); region != "" {
		out.Header.Del("Authorization")
		out = signer.SignV4(*out, t.c.AccessKeyID, t.c.SecretAccessKey, "", region)
	}
	return t.base.RoundTrip(out)
}

func addPath(u *url.URL, path string) {
	path = strings.TrimRight(path, "/")
	u.RawPath = s3utils.EncodePath(path) + u.EscapedPath()
	u.Path = path + u.Path
}

// signedRegion reads the region of a V4 credential (…/date/region/s3/aws4_request).
func signedRegion(credential string) string {
	credential, _, _ = strings.Cut(credential, ",")
	parts := strings.Split(credential, "/")
	if len(parts) < 5 {
		return ""
	}
	return parts[len(parts)-3]
}

// PresignGet is a temporary link to one object.
func PresignGet(ctx context.Context, cl *minio.Client, c Config, bucket, key string, life time.Duration) (string, error) {
	u, err := cl.PresignedGetObject(ctx, bucket, key, life, nil)
	if err != nil {
		return "", err
	}
	base, err := url.Parse(c.URL)
	if err != nil {
		return "", err
	}
	if base.Path == "" || base.Path == "/" {
		return u.String(), nil
	}
	// The link never passes the transport: sign it again with the path.
	q := u.Query()
	region := signedRegion(q.Get("X-Amz-Credential"))
	u.Scheme, u.RawQuery = base.Scheme, ""
	addPath(u, base.Path)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	return signer.PreSignV4(*req, c.AccessKeyID, c.SecretAccessKey, "", region, int64(life.Seconds())).URL.String(), nil
}
