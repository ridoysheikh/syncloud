package dns

// The webhook provider: any DNS service behind an endpoint of your own. Each
// call is one signed POST; docs/guides/domains-dns-certificates.md has the
// protocol.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// WebhookRequest is what the endpoint is asked: verify, zones, records,
// create, update or delete.
type WebhookRequest struct {
	Action string  `json:"action"`
	ZoneID string  `json:"zoneId,omitempty"`
	ID     string  `json:"id,omitempty"`
	Record *Record `json:"record,omitempty"`
}

// WebhookResponse is its answer; a failure is a status from 300 up with
// {"error": "why"}.
type WebhookResponse struct {
	Zones   []ZoneInfo `json:"zones,omitempty"`
	Records []Record   `json:"records,omitempty"`
	Record  *Record    `json:"record,omitempty"`
}

// WebhookSignature is the X-SynCloud-Signature of a body sent at timestamp
// (X-SynCloud-Timestamp, Unix seconds).
func WebhookSignature(secret, timestamp string, body []byte) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(timestamp + "."))
	h.Write(body)
	return "sha256=" + hex.EncodeToString(h.Sum(nil))
}

type webhook struct {
	url, secret string
	http        *http.Client
}

// newWebhook takes "URL SECRET". Plain HTTP only reaches private addresses.
func newWebhook(token string, hc *http.Client) (*webhook, error) {
	raw, secret, ok := strings.Cut(strings.TrimSpace(token), " ")
	secret = strings.TrimSpace(secret)
	u, err := url.Parse(raw)
	if !ok || secret == "" || err != nil || u.Host == "" {
		return nil, invalid("webhook: give the endpoint's URL and a shared secret")
	}
	private := u.Hostname() == "localhost"
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		private = ip.IsLoopback() || ip.IsPrivate()
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && private) {
		return nil, invalid("webhook: the URL must be https (http only for a private address)")
	}
	return &webhook{url: u.String(), secret: secret, http: apiClient(hc)}, nil
}

func (h *webhook) call(ctx context.Context, in WebhookRequest) (WebhookResponse, error) {
	var out WebhookResponse
	body, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	raw, err := apiCall(ctx, h.http, "webhook", func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, "POST", h.url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		stamp := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-SynCloud-Timestamp", stamp)
		req.Header.Set("X-SynCloud-Signature", WebhookSignature(h.secret, stamp, body))
		return req, nil
	}, func(b []byte) string {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		return e.Error
	})
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return out, err
	}
	return out, json.Unmarshal(raw, &out)
}

func (h *webhook) Verify(ctx context.Context) error {
	_, err := h.call(ctx, WebhookRequest{Action: "verify"})
	return err
}

func (h *webhook) Zones(ctx context.Context) ([]ZoneInfo, error) {
	out, err := h.call(ctx, WebhookRequest{Action: "zones"})
	return out.Zones, err
}

func (h *webhook) Records(ctx context.Context, zone string) ([]Record, error) {
	out, err := h.call(ctx, WebhookRequest{Action: "records", ZoneID: zone})
	return out.Records, err
}

func (h *webhook) write(ctx context.Context, in WebhookRequest) (Record, error) {
	out, err := h.call(ctx, in)
	if err != nil {
		return Record{}, err
	}
	if out.Record == nil || out.Record.ID == "" {
		return Record{}, &Error{Provider: "webhook", Message: "the answer has no record with an id"}
	}
	return *out.Record, nil
}

func (h *webhook) Create(ctx context.Context, zone string, r Record) (Record, error) {
	return h.write(ctx, WebhookRequest{Action: "create", ZoneID: zone, Record: &r})
}

func (h *webhook) Update(ctx context.Context, zone, id string, r Record) (Record, error) {
	return h.write(ctx, WebhookRequest{Action: "update", ZoneID: zone, ID: id, Record: &r})
}

func (h *webhook) Delete(ctx context.Context, zone, id string) error {
	_, err := h.call(ctx, WebhookRequest{Action: "delete", ZoneID: zone, ID: id})
	return err
}
