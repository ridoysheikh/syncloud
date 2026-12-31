// Package s3test is an in-memory S3 server for tests. Only NewSigned checks
// signatures.
package s3test

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type object struct {
	data []byte
	at   time.Time
}

// Server is the fake.
type Server struct {
	URL string

	mu      sync.Mutex
	buckets map[string]map[string]object
	parts   map[string]map[int][]byte
	uploads int
	deny    string
	// prefix is the path the server sits under; secret, when set, is what
	// every request must be signed with.
	prefix, secret string
}

// Deny refuses every request with an S3 error code ("" accepts them again).
func (s *Server) Deny(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deny = code
}

// New starts a server with the given buckets; it stops with the test.
func New(t testing.TB, buckets ...string) *Server { return start(t, "", "", buckets) }

// NewSigned starts a server under a path ("" for none) that refuses requests
// not signed with secret, path included.
func NewSigned(t testing.TB, prefix, secret string, buckets ...string) *Server {
	return start(t, prefix, secret, buckets)
}

func start(t testing.TB, prefix, secret string, buckets []string) *Server {
	s := &Server{prefix: prefix, secret: secret, buckets: map[string]map[string]object{}, parts: map[string]map[int][]byte{}}
	for _, b := range buckets {
		s.buckets[b] = map[string]object{}
	}
	h := httptest.NewServer(s)
	t.Cleanup(h.Close)
	s.URL = h.URL + prefix
	return s
}

// Put stores an object, last modified at.
func (s *Server) Put(bucket, key string, data []byte, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buckets[bucket][key] = object{data: bytes.Clone(data), at: at}
}

// Get returns an object's content.
func (s *Server) Get(bucket, key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.buckets[bucket][key]
	return o.data, ok
}

// Keys lists a bucket's objects in order.
func (s *Server) Keys(bucket string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for k := range s.buckets[bucket] {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func etag(b []byte) string {
	sum := md5.Sum(b)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, code)
}

func writeXML(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(v)
}

// body reads a request body, undoing the chunked encoding of a streamed
// signature.
func body(r *http.Request) ([]byte, error) {
	if !strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		return io.ReadAll(r.Body)
	}
	br := bufio.NewReader(r.Body)
	var out bytes.Buffer
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		size, err := strconv.ParseInt(strings.SplitN(strings.TrimSpace(line), ";", 2)[0], 16, 64)
		if err != nil {
			return nil, err
		}
		if size == 0 {
			_, _ = io.Copy(io.Discard, br)
			return out.Bytes(), nil
		}
		if _, err := io.CopyN(&out, br, size); err != nil {
			return nil, err
		}
		if _, err := br.ReadString('\n'); err != nil {
			return nil, err
		}
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.secret != "" && !signed(r, s.secret) {
		fail(w, http.StatusForbidden, "SignatureDoesNotMatch")
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, s.prefix)
	if !ok {
		fail(w, http.StatusNotFound, "NotFound")
		return
	}
	bucket, key, _ := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
	q := r.URL.Query()
	var data []byte
	if r.Method == http.MethodPut || r.Method == http.MethodPost {
		var err error
		if data, err = body(r); err != nil {
			fail(w, http.StatusBadRequest, "IncompleteBody")
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deny != "" {
		fail(w, http.StatusForbidden, s.deny)
		return
	}
	if bucket == "" {
		type b struct{ Name string }
		var res struct {
			XMLName xml.Name `xml:"ListAllMyBucketsResult"`
			Buckets []b      `xml:"Buckets>Bucket"`
		}
		for name := range s.buckets {
			res.Buckets = append(res.Buckets, b{name})
		}
		writeXML(w, res)
		return
	}
	objs, ok := s.buckets[bucket]
	if !ok {
		fail(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	switch {
	case key == "" && q.Has("location"):
		writeXML(w, struct {
			XMLName xml.Name `xml:"LocationConstraint"`
		}{})
	case key == "" && r.Method == http.MethodGet:
		s.list(w, objs, q.Get("prefix"), q.Get("delimiter"), q.Get("start-after"))
	case key == "":
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPost && q.Has("uploads"):
		s.uploads++
		id := strconv.Itoa(s.uploads)
		s.parts[id] = map[int][]byte{}
		writeXML(w, struct {
			XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
			UploadID string   `xml:"UploadId"`
		}{UploadID: id})
	case r.Method == http.MethodPut && q.Has("partNumber"):
		n, _ := strconv.Atoi(q.Get("partNumber"))
		s.parts[q.Get("uploadId")][n] = data
		w.Header().Set("ETag", etag(data))
	case r.Method == http.MethodPost && q.Has("uploadId"):
		parts := s.parts[q.Get("uploadId")]
		var all []byte
		for n := 1; n <= len(parts); n++ {
			all = append(all, parts[n]...)
		}
		objs[key] = object{data: all, at: time.Now()}
		writeXML(w, struct {
			XMLName     xml.Name `xml:"CompleteMultipartUploadResult"`
			Bucket, Key string
			ETag        string
		}{Bucket: bucket, Key: key, ETag: etag(all)})
	case r.Method == http.MethodPut:
		objs[key] = object{data: data, at: time.Now()}
		w.Header().Set("ETag", etag(data))
	case r.Method == http.MethodDelete:
		delete(objs, key)
		delete(s.parts, q.Get("uploadId"))
		w.WriteHeader(http.StatusNoContent)
	default:
		o, ok := objs[key]
		if !ok {
			fail(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		w.Header().Set("ETag", etag(o.data))
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", o.at, bytes.NewReader(o.data))
	}
}

func (s *Server) list(w http.ResponseWriter, objs map[string]object, prefix, delimiter, after string) {
	type entry struct {
		Key          string
		LastModified string
		ETag         string
		Size         int
	}
	type common struct{ Prefix string }
	res := struct {
		XMLName        xml.Name `xml:"ListBucketResult"`
		IsTruncated    bool
		Contents       []entry
		CommonPrefixes []common
	}{}
	keys := make([]string, 0, len(objs))
	for k := range objs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	seen := map[string]bool{}
	for _, k := range keys {
		if !strings.HasPrefix(k, prefix) || k <= after {
			continue
		}
		if delimiter != "" {
			if i := strings.Index(k[len(prefix):], delimiter); i >= 0 {
				p := k[:len(prefix)+i+len(delimiter)]
				if !seen[p] {
					seen[p] = true
					res.CommonPrefixes = append(res.CommonPrefixes, common{p})
				}
				continue
			}
		}
		o := objs[k]
		res.Contents = append(res.Contents, entry{Key: k, LastModified: o.at.UTC().Format("2006-01-02T15:04:05.000Z"), ETag: etag(o.data), Size: len(o.data)})
	}
	writeXML(w, res)
}
