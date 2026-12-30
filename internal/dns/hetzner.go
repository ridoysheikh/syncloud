package dns

// Hetzner DNS through the Cloud API: zones hold record sets (name and type)
// with one or more values, and changes are actions that finish later.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// DefaultHetznerAPI is Hetzner's Cloud API.
const DefaultHetznerAPI = "https://api.hetzner.cloud/v1"

type hetzner struct {
	token, base string
	http        *http.Client
	mu          sync.Mutex // a set is read, changed and written
}

func newHetzner(token, base string, hc *http.Client) *hetzner {
	if base == "" {
		base = DefaultHetznerAPI
	}
	return &hetzner{token: token, base: strings.TrimRight(base, "/"), http: apiClient(hc)}
}

type hzValue struct {
	Value   string `json:"value"`
	Comment string `json:"comment,omitempty"`
}

type hzRRSet struct {
	Name    string    `json:"name"`
	Type    string    `json:"type"`
	TTL     *int      `json:"ttl,omitempty"`
	Records []hzValue `json:"records"`
}

type hzAction struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type hzPage struct {
	Pagination struct {
		Next *int `json:"next_page"`
	} `json:"pagination"`
}

func (h *hetzner) do(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	raw, err := apiCall(ctx, h.http, "Hetzner", func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, method, h.base+path, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+h.token)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	}, func(b []byte) string {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		return e.Error.Message
	})
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// change runs a change and waits for its action: a failed one would
// otherwise look like success.
func (h *hetzner) change(ctx context.Context, method, path string, body any) error {
	var out struct {
		Action hzAction `json:"action"`
	}
	if err := h.do(ctx, method, path, body, &out); err != nil {
		return err
	}
	a := out.Action
	for i := 0; a.Status == "running" && i < 40; i++ {
		if err := h.do(ctx, "GET", "/actions/"+strconv.FormatInt(a.ID, 10), nil, &out); err != nil {
			return err
		}
		if a = out.Action; a.Status == "running" {
			if err := sleep(ctx, apiBackoff); err != nil {
				return err
			}
		}
	}
	if a.Status == "error" {
		msg := "the change failed"
		if a.Error != nil {
			msg = a.Error.Message
		}
		return &Error{Provider: "Hetzner", Message: msg}
	}
	return nil
}

func (h *hetzner) Verify(ctx context.Context) error {
	return h.do(ctx, "GET", "/zones?per_page=1", nil, nil)
}

func (h *hetzner) Zones(ctx context.Context) ([]ZoneInfo, error) {
	var out []ZoneInfo
	for page := 1; ; {
		var got struct {
			Zones []struct {
				Name   string `json:"name"`
				Mode   string `json:"mode"`
				Status string `json:"status"`
				NS     struct {
					Assigned []string `json:"assigned"`
				} `json:"authoritative_nameservers"`
			} `json:"zones"`
			Meta hzPage `json:"meta"`
		}
		if err := h.do(ctx, "GET", "/zones?per_page=50&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		for _, z := range got.Zones {
			if z.Mode == "secondary" {
				continue // its records are another server's
			}
			info := ZoneInfo{ID: Fqdn(z.Name), Name: Fqdn(z.Name), Status: z.Status}
			if z.Status == "ok" {
				info.Status = "active"
			}
			for _, ns := range z.NS.Assigned {
				info.NameServers = append(info.NameServers, Fqdn(ns))
			}
			out = append(out, info)
		}
		if got.Meta.Pagination.Next == nil {
			return out, nil
		}
		page = *got.Meta.Pagination.Next
	}
}

// records of one set, one per value.
func (h *hetzner) records(zone string, s hzRRSet) []Record {
	var out []Record
	for _, v := range s.Records {
		r := Record{Type: s.Type, Name: absoluteName(s.Name, zone), TTL: 1, Comment: v.Comment}
		if s.TTL != nil {
			r.TTL = *s.TTL
		}
		r = fromZoneValue(r, v.Value, zone)
		r.ID = setID(r.Name, r.Type, r.Content)
		out = append(out, r)
	}
	return out
}

func (h *hetzner) Records(ctx context.Context, zone string) ([]Record, error) {
	var out []Record
	for page := 1; ; {
		var got struct {
			Sets []hzRRSet `json:"rrsets"`
			Meta hzPage    `json:"meta"`
		}
		if err := h.do(ctx, "GET", "/zones/"+url.PathEscape(zone)+"/rrsets?per_page=50&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		for _, s := range got.Sets {
			out = append(out, h.records(zone, s)...)
		}
		if got.Meta.Pagination.Next == nil {
			return out, nil
		}
		page = *got.Meta.Pagination.Next
	}
}

func setPath(zone, rel, typ string) string {
	return "/zones/" + url.PathEscape(zone) + "/rrsets/" + url.PathEscape(rel) + "/" + url.PathEscape(typ)
}

// set reads one record set; nil when there is none.
func (h *hetzner) set(ctx context.Context, zone, rel, typ string) (*hzRRSet, error) {
	var got struct {
		Set hzRRSet `json:"rrset"`
	}
	err := h.do(ctx, "GET", setPath(zone, rel, typ), nil, &got)
	var perr *Error
	if errors.As(err, &perr) && perr.Status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &got.Set, nil
}

// find is the position of a content among a set's values.
func (h *hetzner) find(zone string, s *hzRRSet, content string) int {
	if s == nil {
		return -1
	}
	return slices.IndexFunc(h.records(zone, *s), func(r Record) bool { return contentKey(r.Type, r.Content) == contentKey(r.Type, content) })
}

func (h *hetzner) setTTL(ctx context.Context, zone string, s *hzRRSet, ttl int) error {
	if ttl <= 1 || s.TTL != nil && *s.TTL == ttl {
		return nil
	}
	return h.change(ctx, "POST", setPath(zone, s.Name, s.Type)+"/actions/change_ttl", map[string]int{"ttl": ttl})
}

func (h *hetzner) Create(ctx context.Context, zone string, r Record) (Record, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.create(ctx, zone, r)
}

func (h *hetzner) create(ctx context.Context, zone string, r Record) (Record, error) {
	r.Type, r.Name, r.Proxied = normType(r.Type), Fqdn(r.Name), false
	rel := relative(r.Name, zone)
	cur, err := h.set(ctx, zone, rel, r.Type)
	if err != nil {
		return Record{}, err
	}
	value := hzValue{Value: zoneValue(r), Comment: r.Comment}
	switch {
	case cur == nil:
		s := hzRRSet{Name: rel, Type: r.Type, Records: []hzValue{value}}
		if r.TTL > 1 {
			s.TTL = &r.TTL
		}
		err = h.change(ctx, "POST", "/zones/"+url.PathEscape(zone)+"/rrsets", s)
	default:
		if h.find(zone, cur, r.Content) < 0 {
			err = h.change(ctx, "POST", setPath(zone, rel, r.Type)+"/actions/add_records", map[string]any{"records": []hzValue{value}})
		}
		if err == nil {
			err = h.setTTL(ctx, zone, cur, r.TTL)
		}
	}
	if err != nil {
		return Record{}, err
	}
	r.ID = setID(r.Name, r.Type, r.Content)
	return r, nil
}

func (h *hetzner) Update(ctx context.Context, zone, id string, r Record) (Record, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	name, typ, content, err := parseSetID("Hetzner", id)
	if err != nil {
		return Record{}, err
	}
	r.Type, r.Name, r.Proxied = normType(r.Type), Fqdn(r.Name), false
	if r.Name != name || r.Type != typ {
		made, err := h.create(ctx, zone, r)
		if err != nil {
			return Record{}, err
		}
		return made, h.delete(ctx, zone, name, typ, content)
	}
	rel := relative(name, zone)
	cur, err := h.set(ctx, zone, rel, typ)
	if err != nil {
		return Record{}, err
	}
	i := h.find(zone, cur, content)
	if i < 0 {
		return Record{}, &Error{Provider: "Hetzner", Status: http.StatusNotFound, Message: "no such record"}
	}
	if contentKey(typ, r.Content) != contentKey(typ, content) {
		values := slices.Clone(cur.Records)
		values[i] = hzValue{Value: zoneValue(r), Comment: r.Comment}
		if err := h.change(ctx, "POST", setPath(zone, rel, typ)+"/actions/set_records", map[string]any{"records": values}); err != nil {
			return Record{}, err
		}
	}
	if err := h.setTTL(ctx, zone, cur, r.TTL); err != nil {
		return Record{}, err
	}
	r.ID = setID(r.Name, r.Type, r.Content)
	return r, nil
}

func (h *hetzner) Delete(ctx context.Context, zone, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	name, typ, content, err := parseSetID("Hetzner", id)
	if err != nil {
		return err
	}
	return h.delete(ctx, zone, name, typ, content)
}

func (h *hetzner) delete(ctx context.Context, zone, name, typ, content string) error {
	rel := relative(name, zone)
	cur, err := h.set(ctx, zone, rel, typ)
	if err != nil {
		return err
	}
	i := h.find(zone, cur, content)
	if i < 0 {
		return &Error{Provider: "Hetzner", Status: http.StatusNotFound, Message: "no such record"}
	}
	// The value as Hetzner holds it: ours may be written differently.
	return h.change(ctx, "POST", setPath(zone, rel, typ)+"/actions/remove_records", map[string]any{"records": []hzValue{{Value: cur.Records[i].Value}}})
}
