package s3conn

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"

	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
)

func TestParseURL(t *testing.T) {
	for in, want := range map[string]string{
		" http://10.0.0.5:9000/ ":               "http://10.0.0.5:9000",
		"https://s3.eu-central-1.amazonaws.com": "https://s3.eu-central-1.amazonaws.com",
		"https://x.supabase.co/storage/v1/s3/":  "https://x.supabase.co/storage/v1/s3",
		"https://gw.example.com/my%20store":     "https://gw.example.com/my%20store",
		"ftp://host":                            "",
		"host:9000":                             "",
		"https://":                              "",
		"https://key:secret@host":               "",
		"https://host/path?x=1":                 "",
		"https://host/path#part":                "",
	} {
		got, err := ParseURL(in)
		if got != want || (err != nil) != (want == "") {
			t.Errorf("ParseURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

// Every operation SynCloud uses, against a server that checks signatures.
func TestAddresses(t *testing.T) {
	for _, prefix := range []string{"", "/storage/v1/s3", "/a b/s3"} {
		t.Run("path="+prefix, func(t *testing.T) {
			ctx := context.Background()
			srv := s3test.NewSigned(t, prefix, "s3cr3t", "media")
			addr, err := ParseURL(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			cfg := Config{URL: addr, AccessKeyID: "AK", SecretAccessKey: "s3cr3t", PathStyle: true}
			cl, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if bs, err := cl.ListBuckets(ctx); err != nil || len(bs) != 1 {
				t.Fatalf("buckets: %v %v", bs, err)
			}
			const key = "a dir/file +(1)=&é.txt"
			put := func(key string, data []byte, o minio.PutObjectOptions) {
				t.Helper()
				if _, err := cl.PutObject(ctx, "media", key, bytes.NewReader(data), int64(len(data)), o); err != nil {
					t.Fatalf("put %q: %v", key, err)
				}
				if got, ok := srv.Get("media", key); !ok || !bytes.Equal(got, data) {
					t.Fatalf("stored %q: %d bytes, want %d", key, len(got), len(data))
				}
			}
			put(key, []byte("hello"), minio.PutObjectOptions{})
			put("big", bytes.Repeat([]byte("0123456789"), 1<<20+1), minio.PutObjectOptions{PartSize: 5 << 20})

			o, err := cl.GetObject(ctx, "media", key, minio.GetObjectOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if b, err := io.ReadAll(o); err != nil || string(b) != "hello" {
				t.Fatalf("get: %q %v", b, err)
			}
			if st, err := cl.StatObject(ctx, "media", key, minio.StatObjectOptions{}); err != nil || st.Size != 5 {
				t.Fatalf("stat: %+v %v", st, err)
			}
			var listed []string
			for x := range cl.ListObjects(ctx, "media", minio.ListObjectsOptions{Prefix: "a dir/", Recursive: true}) {
				if x.Err != nil {
					t.Fatal(x.Err)
				}
				listed = append(listed, x.Key)
			}
			if len(listed) != 1 || listed[0] != key {
				t.Fatalf("list: %q", listed)
			}
			link, err := PresignGet(ctx, cl, cfg, "media", key, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			res, err := http.Get(link)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if b, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK || string(b) != "hello" {
				t.Fatalf("link: %d %q", res.StatusCode, b)
			}
			if err := cl.RemoveObject(ctx, "media", key, minio.RemoveObjectOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, ok := srv.Get("media", key); ok {
				t.Fatal("not removed")
			}

			cfg.SecretAccessKey = "wrong"
			bad, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := bad.ListBuckets(ctx); err == nil {
				t.Fatal("the fake server accepted a wrong secret")
			}
		})
	}
}
