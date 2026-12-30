package sysinfo

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// metadata serves the given paths like a provider's metadata service; AWS's
// paths need the session token it hands out (IMDSv2).
func metadata(t *testing.T, paths map[string]string, needToken bool) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if needToken && r.Method == http.MethodPut && r.URL.Path == "/latest/api/token" &&
			r.Header.Get("X-aws-ec2-metadata-token-ttl-seconds") != "" {
			_, _ = io.WriteString(w, "tok")
			return
		}
		v, ok := paths[r.URL.Path]
		if !ok || (needToken && r.Header.Get("X-aws-ec2-metadata-token") != "tok") {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, v)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestDetectPlace(t *testing.T) {
	for name, c := range map[string]struct {
		paths                  map[string]string
		token                  bool
		region, zone, provider string
	}{
		"hetzner": {map[string]string{"/hetzner/v1/metadata/region": "eu-central\n", "/hetzner/v1/metadata/availability-zone": "fsn1-dc14"}, false,
			"eu-central", "fsn1-dc14", "hetzner"},
		"digitalocean": {map[string]string{"/metadata/v1/region": "nyc3"}, false, "nyc3", "", "digitalocean"},
		"aws": {map[string]string{"/latest/meta-data/placement/region": "eu-west-1", "/latest/meta-data/placement/availability-zone": "eu-west-1b"}, true,
			"eu-west-1", "eu-west-1b", "aws"},
		"a server without metadata": {map[string]string{}, false, "", "", ""},
		// A catch-all page answering everything is not a region.
		"a web page": {map[string]string{"/hetzner/v1/metadata/region": "<html>hello</html>"}, false, "", "", ""},
	} {
		region, zone, provider := detectPlace(context.Background(), metadata(t, c.paths, c.token))
		if region != c.region || zone != c.zone || provider != c.provider {
			t.Errorf("%s: %q %q %q", name, region, zone, provider)
		}
	}
}

func TestDetectPlaceGivesUp(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	start := time.Now()
	if region, _, _ := detectPlace(context.Background(), srv.URL); region != "" || time.Since(start) > 3*time.Second {
		t.Errorf("region %q after %s", region, time.Since(start))
	}
}
