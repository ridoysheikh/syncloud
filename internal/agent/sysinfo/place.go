package sysinfo

// Where the server is, from its provider's metadata service (Phase 30b). Read
// once when the agent starts; no answer means unknown.

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	metadataURL = "http://169.254.169.254"
	placeLimit  = time.Second
)

// A label, not whatever page answers on that address.
var placeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

// Place returns the server's region and zone and the provider that said so.
// All "" on a server without a metadata service SynCloud knows.
func Place(ctx context.Context) (region, zone, provider string) {
	return detectPlace(ctx, metadataURL)
}

func detectPlace(ctx context.Context, base string) (region, zone, provider string) {
	ctx, cancel := context.WithTimeout(ctx, placeLimit)
	defer cancel()
	// No proxy: the address is this host's own link.
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	call := func(method, path string, headers ...string) string {
		req, err := http.NewRequestWithContext(ctx, method, base+path, nil)
		if err != nil {
			return ""
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := client.Do(req)
		if err != nil {
			return ""
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 256))
		if err != nil || resp.StatusCode != http.StatusOK {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	label := func(s string) string {
		if placeName.MatchString(s) {
			return s
		}
		return ""
	}
	type found struct{ region, zone, provider string }
	asks := []func() found{
		func() found {
			r := label(call(http.MethodGet, "/hetzner/v1/metadata/region"))
			if r == "" {
				return found{}
			}
			return found{r, label(call(http.MethodGet, "/hetzner/v1/metadata/availability-zone")), "hetzner"}
		},
		func() found {
			return found{region: label(call(http.MethodGet, "/metadata/v1/region")), provider: "digitalocean"}
		},
		func() found {
			token := call(http.MethodPut, "/latest/api/token", "X-aws-ec2-metadata-token-ttl-seconds", "60")
			if token == "" {
				return found{}
			}
			h := []string{"X-aws-ec2-metadata-token", token}
			r := label(call(http.MethodGet, "/latest/meta-data/placement/region", h...))
			if r == "" {
				return found{}
			}
			return found{r, label(call(http.MethodGet, "/latest/meta-data/placement/availability-zone", h...)), "aws"}
		},
	}
	answers := make(chan found, len(asks))
	for _, ask := range asks {
		go func() { answers <- ask() }()
	}
	for range asks {
		if f := <-answers; f.region != "" {
			return f.region, f.zone, f.provider
		}
	}
	return "", "", ""
}
