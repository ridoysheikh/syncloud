package dns

// What the providers share: one call with a few retries, record IDs for
// APIs that keep sets of values, and TXT values as zone files write them.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// apiBackoff is the first wait when a provider says to slow down.
var apiBackoff = 500 * time.Millisecond

const apiAttempts = 3

// apiCall sends the request build makes. It tries again, waiting longer each
// time, while the provider says to slow down. message reads the provider's
// error text; any status from 300 up is an *Error.
func apiCall(ctx context.Context, hc *http.Client, provider string, build func() (*http.Request, error), message func(body []byte) string) ([]byte, error) {
	for attempt := 1; ; attempt++ {
		req, err := build()
		if err != nil {
			return nil, err
		}
		resp, err := hc.Do(req)
		if err != nil {
			// A webhook's URL is a secret, and errors are stored and shown.
			var ue *url.Error
			if errors.As(err, &ue) {
				err = fmt.Errorf("request to %s failed: %w", req.URL.Host, ue.Err)
			}
			return nil, &Error{Provider: provider, Message: err.Error()}
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if err != nil {
			return nil, &Error{Provider: provider, Status: resp.StatusCode, Message: err.Error()}
		}
		if resp.StatusCode < 300 {
			return body, nil
		}
		msg := message(body)
		busy := resp.StatusCode == http.StatusTooManyRequests ||
			strings.Contains(string(body), "Throttling") || strings.Contains(string(body), "PriorRequestNotComplete")
		if !busy || attempt == apiAttempts {
			return nil, &Error{Provider: provider, Status: resp.StatusCode, Message: firstNonEmpty(msg, resp.Status)}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(apiBackoff * time.Duration(attempt*attempt)):
		}
	}
}

func apiClient(hc *http.Client) *http.Client {
	if hc != nil {
		return hc
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// setID names one value of a record set: full name, type and value.
func setID(name, typ, content string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(name + "\x00" + typ + "\x00" + content))
}

func parseSetID(provider, id string) (name, typ, content string, err error) {
	raw, err := base64.RawURLEncoding.DecodeString(id)
	parts := strings.SplitN(string(raw), "\x00", 3)
	if err != nil || len(parts) != 3 {
		return "", "", "", &Error{Provider: provider, Status: http.StatusNotFound, Message: "no such record"}
	}
	return parts[0], parts[1], parts[2], nil
}

// txtQuote writes a TXT value as quoted strings of at most 255 bytes.
func txtQuote(v string) string {
	var parts []string
	for first := true; first || v != ""; first = false {
		n := min(len(v), 255)
		parts = append(parts, `"`+strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v[:n])+`"`)
		v = v[n:]
	}
	return strings.Join(parts, " ")
}

// txtUnquote joins quoted strings back; an unquoted value stays as it is.
func txtUnquote(v string) string {
	if !strings.HasPrefix(v, `"`) {
		return v
	}
	var out strings.Builder
	in := false
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case c == '"':
			in = !in
		case !in:
		case c == '\\' && i+1 < len(v):
			// \ooo is a byte in octal; anything else stands for itself.
			if i+3 < len(v) {
				if n, err := strconv.ParseUint(v[i+1:i+4], 8, 8); err == nil {
					out.WriteByte(byte(n))
					i += 3
					continue
				}
			}
			out.WriteByte(v[i+1])
			i++
		default:
			out.WriteByte(c)
		}
	}
	return out.String()
}

// zoneValue writes a record's content as a zone file does: names end with a
// dot, MX and SRV carry their priority.
func zoneValue(r Record) string {
	switch r.Type {
	case "TXT":
		return txtQuote(r.Content)
	case "CNAME", "NS":
		return strings.TrimSuffix(r.Content, ".") + "."
	case "MX", "SRV":
		p := 0
		if r.Priority != nil {
			p = *r.Priority
		}
		return fmt.Sprintf("%d %s.", p, strings.TrimSuffix(r.Content, "."))
	}
	return r.Content
}

// fromZoneValue reads a zone-file value back into a record. A name without
// a final dot is relative to zone when one is given.
func fromZoneValue(r Record, value, zone string) Record {
	absolute := func(n string) string {
		switch {
		case strings.HasSuffix(n, "."):
			return strings.TrimSuffix(n, ".")
		case zone == "":
			return n
		case n == "@":
			return zone
		}
		return n + "." + zone
	}
	switch r.Type {
	case "TXT":
		r.Content = txtUnquote(value)
	case "CNAME", "NS":
		r.Content = absolute(value)
	case "MX", "SRV":
		prio, rest, ok := strings.Cut(value, " ")
		n, err := strconv.Atoi(prio)
		if !ok || err != nil {
			r.Content = value
			break
		}
		if i := strings.LastIndex(rest, " "); i >= 0 { // SRV: weight port target
			rest = rest[:i+1] + absolute(rest[i+1:])
		} else {
			rest = absolute(rest)
		}
		r.Priority, r.Content = &n, rest
	default:
		r.Content = value
	}
	return r
}

// relative is a full name as written inside its zone ("@" is the zone).
func relative(name, zone string) string {
	name, zone = Fqdn(name), Fqdn(zone)
	if name == zone {
		return "@"
	}
	return strings.TrimSuffix(name, "."+zone)
}

func absoluteName(rel, zone string) string {
	if rel == "@" || rel == "" {
		return zone
	}
	return rel + "." + zone
}

// sleep waits, unless ctx ends first.
func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
