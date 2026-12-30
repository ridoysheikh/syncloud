// Package awssig signs requests with AWS Signature Version 4.
package awssig

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
)

// Sign signs a request whose only signed headers are the host, the date and
// the content type, when one is set.
func Sign(r *http.Request, body []byte, keyID, secret, region, service string, at time.Time) {
	stamp := at.UTC().Format("20060102T150405Z")
	day := stamp[:8]
	r.Header.Set("X-Amz-Date", stamp)
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	sum := func(b []byte) string {
		h := sha256.Sum256(b)
		return hex.EncodeToString(h[:])
	}
	headers, names := "host:"+r.URL.Host+"\nx-amz-date:"+stamp+"\n", "host;x-amz-date"
	if ct := r.Header.Get("Content-Type"); ct != "" {
		headers, names = "content-type:"+ct+"\n"+headers, "content-type;"+names
	}
	canonical := strings.Join([]string{
		r.Method,
		path,
		strings.ReplaceAll(r.URL.Query().Encode(), "+", "%20"), // sorted by name
		headers,
		names,
		sum(body),
	}, "\n")
	scope := day + "/" + region + "/" + service + "/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + sum([]byte(canonical))
	mac := func(key []byte, v string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(v))
		return h.Sum(nil)
	}
	key := mac(mac(mac(mac([]byte("AWS4"+secret), day), region), service), "aws4_request")
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+keyID+"/"+scope+
		", SignedHeaders="+names+", Signature="+hex.EncodeToString(mac(key, toSign)))
}
