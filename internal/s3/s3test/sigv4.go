package s3test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// signed checks an AWS Signature V4, in the header or a presigned link, as a
// server does: from the path it received, sharing no code with the client.
func signed(r *http.Request, secret string) bool {
	q := r.URL.Query()
	credential, headers, signature := q.Get("X-Amz-Credential"), q.Get("X-Amz-SignedHeaders"), q.Get("X-Amz-Signature")
	date, payload := q.Get("X-Amz-Date"), "UNSIGNED-PAYLOAD"
	if auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 "); ok {
		for _, part := range strings.Split(auth, ",") {
			k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
			switch k {
			case "Credential":
				credential = v
			case "SignedHeaders":
				headers = v
			case "Signature":
				signature = v
			}
		}
		date, payload = r.Header.Get("X-Amz-Date"), r.Header.Get("X-Amz-Content-Sha256")
	}
	_, scope, ok := strings.Cut(credential, "/")
	if !ok || signature == "" {
		return false
	}

	var query []string
	for k, vs := range q {
		if k == "X-Amz-Signature" {
			continue
		}
		for _, v := range vs {
			query = append(query, encode(k, true)+"="+encode(v, true))
		}
	}
	slices.Sort(query)
	var canon strings.Builder
	fmt.Fprintf(&canon, "%s\n%s\n%s\n", r.Method, encode(r.URL.Path, false), strings.Join(query, "&"))
	for _, h := range strings.Split(headers, ";") {
		v := strings.Join(r.Header.Values(h), ",")
		switch h {
		case "host":
			v = r.Host
		case "content-length":
			v = strconv.FormatInt(r.ContentLength, 10)
		}
		fmt.Fprintf(&canon, "%s:%s\n", h, strings.TrimSpace(v))
	}
	fmt.Fprintf(&canon, "\n%s\n%s", headers, payload)

	sum := sha256.Sum256([]byte(canon.String()))
	key := []byte("AWS4" + secret)
	for _, part := range strings.Split(scope, "/") {
		key = mac(key, part)
	}
	want := hex.EncodeToString(mac(key, "AWS4-HMAC-SHA256\n"+date+"\n"+scope+"\n"+hex.EncodeToString(sum[:])))
	return hmac.Equal([]byte(want), []byte(signature))
}

func mac(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(s))
	return h.Sum(nil)
}

// encode is S3's URI encoding: everything but unreserved characters, and the
// slash in a path.
func encode(s string, slash bool) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c == '-' || c == '.' || c == '_' || c == '~' || (c == '/' && !slash) ||
			(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
