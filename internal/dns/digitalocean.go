package dns

// DigitalOcean DNS: one record per value, names relative to the domain.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// DefaultDigitalOceanAPI is DigitalOcean's API.
const DefaultDigitalOceanAPI = "https://api.digitalocean.com/v2"

type digitalOcean struct {
	token, base string
	http        *http.Client
}

func newDigitalOcean(token, base string, hc *http.Client) *digitalOcean {
	if base == "" {
		base = DefaultDigitalOceanAPI
	}
	return &digitalOcean{token: token, base: strings.TrimRight(base, "/"), http: apiClient(hc)}
}

type doRecord struct {
	ID       int64  `json:"id,omitempty"`
	Type     string `json:"type"`
	Name     string `json:"name"`
	Data     string `json:"data"`
	TTL      int    `json:"ttl,omitempty"`
	Priority *int   `json:"priority,omitempty"`
	Weight   *int   `json:"weight,omitempty"`
	Port     *int   `json:"port,omitempty"`
	Flags    *int   `json:"flags,omitempty"`
	Tag      string `json:"tag,omitempty"`
}

type doLinks struct {
	Pages struct {
		Next string `json:"next"`
	} `json:"pages"`
}

// next is the page the answer says follows, 0 at the end. Only its number
// is used: the token never goes to an address from an answer.
func (l doLinks) next() int {
	u, err := url.Parse(l.Pages.Next)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(u.Query().Get("page"))
	return n
}

func (d *digitalOcean) do(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	raw, err := apiCall(ctx, d.http, "DigitalOcean", func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, method, d.base+path, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+d.token)
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	}, func(b []byte) string {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e)
		return e.Message
	})
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (d *digitalOcean) Verify(ctx context.Context) error {
	return d.do(ctx, "GET", "/domains?per_page=1", nil, nil)
}

func (d *digitalOcean) Zones(ctx context.Context) ([]ZoneInfo, error) {
	var out []ZoneInfo
	for page := 1; page > 0; {
		var got struct {
			Domains []struct {
				Name string `json:"name"`
			} `json:"domains"`
			Links doLinks `json:"links"`
		}
		if err := d.do(ctx, "GET", "/domains?per_page=200&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		for _, z := range got.Domains {
			out = append(out, ZoneInfo{ID: Fqdn(z.Name), Name: Fqdn(z.Name), Status: "active",
				NameServers: []string{"ns1.digitalocean.com", "ns2.digitalocean.com", "ns3.digitalocean.com"}})
		}
		page = got.Links.next()
	}
	return out, nil
}

func (d *digitalOcean) records(zone string) string {
	return "/domains/" + url.PathEscape(zone) + "/records"
}

func (d *digitalOcean) record(zone string, x doRecord) Record {
	r := Record{ID: strconv.FormatInt(x.ID, 10), Type: x.Type, Name: absoluteName(x.Name, zone), Content: x.Data, TTL: x.TTL}
	// Targets come back as full names without the dot ("@" is the domain).
	target := func(v string) string {
		if v == "@" {
			return zone
		}
		return strings.TrimSuffix(v, ".")
	}
	switch x.Type {
	case "CNAME", "NS":
		r.Content = target(x.Data)
	case "MX":
		r.Content, r.Priority = target(x.Data), x.Priority
	case "SRV":
		if x.Weight != nil && x.Port != nil {
			r.Content = strconv.Itoa(*x.Weight) + " " + strconv.Itoa(*x.Port) + " " + target(x.Data)
		}
		r.Priority = x.Priority
	case "CAA":
		if x.Flags != nil {
			r.Content = strconv.Itoa(*x.Flags) + " " + x.Tag + ` "` + x.Data + `"`
		}
	}
	return r
}

func (d *digitalOcean) body(zone string, r Record) (doRecord, error) {
	x := doRecord{Type: normType(r.Type), Name: relative(r.Name, zone), Data: r.Content, Priority: r.Priority}
	if r.TTL > 1 {
		x.TTL = r.TTL
	}
	target := func(v string) string { return strings.TrimSuffix(v, ".") + "." }
	switch x.Type {
	case "CNAME", "NS", "MX":
		x.Data = target(r.Content)
	case "SRV":
		f := strings.Fields(r.Content)
		if len(f) != 3 {
			return x, invalid("an SRV record is: weight port target")
		}
		w, err1 := strconv.Atoi(f[0])
		p, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			return x, invalid("an SRV record is: weight port target")
		}
		x.Weight, x.Port, x.Data = &w, &p, target(f[2])
	case "CAA":
		f := strings.Fields(r.Content)
		if len(f) != 3 {
			return x, invalid(`a CAA record is: flags tag "value"`)
		}
		flags, err := strconv.Atoi(f[0])
		if err != nil {
			return x, invalid(`a CAA record is: flags tag "value"`)
		}
		x.Flags, x.Tag, x.Data = &flags, f[1], strings.Trim(f[2], `"`)
	}
	return x, nil
}

func (d *digitalOcean) Records(ctx context.Context, zone string) ([]Record, error) {
	var out []Record
	for page := 1; page > 0; {
		var got struct {
			Records []doRecord `json:"domain_records"`
			Links   doLinks    `json:"links"`
		}
		if err := d.do(ctx, "GET", d.records(zone)+"?per_page=200&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		for _, x := range got.Records {
			out = append(out, d.record(zone, x))
		}
		page = got.Links.next()
	}
	return out, nil
}

func (d *digitalOcean) write(ctx context.Context, method, path, zone string, r Record) (Record, error) {
	body, err := d.body(zone, r)
	if err != nil {
		return Record{}, err
	}
	var got struct {
		Record doRecord `json:"domain_record"`
	}
	if err := d.do(ctx, method, path, body, &got); err != nil {
		return Record{}, err
	}
	return d.record(zone, got.Record), nil
}

func (d *digitalOcean) Create(ctx context.Context, zone string, r Record) (Record, error) {
	return d.write(ctx, "POST", d.records(zone), zone, r)
}

func (d *digitalOcean) Update(ctx context.Context, zone, id string, r Record) (Record, error) {
	return d.write(ctx, "PATCH", d.records(zone)+"/"+url.PathEscape(id), zone, r)
}

func (d *digitalOcean) Delete(ctx context.Context, zone, id string) error {
	return d.do(ctx, "DELETE", d.records(zone)+"/"+url.PathEscape(id), nil, nil)
}
