package dns

// Amazon Route 53: record sets (name and type) with one or more values, over
// its XML API, signed with the key pair.

import (
	"bytes"
	"context"
	"encoding/xml"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/awssig"
)

// DefaultRoute53API is Route 53; it is one service for every region and is
// signed for us-east-1.
const DefaultRoute53API = "https://route53.amazonaws.com/2013-04-01"

type route53 struct {
	keyID, secret, base string
	http                *http.Client
	mu                  sync.Mutex // a set is read, changed and written
}

func newRoute53(keyID, secret, base string, hc *http.Client) *route53 {
	if base == "" {
		base = DefaultRoute53API
	}
	return &route53{keyID: keyID, secret: secret, base: strings.TrimRight(base, "/"), http: apiClient(hc)}
}

type r53Set struct {
	Name   string   `xml:"Name"`
	Type   string   `xml:"Type"`
	TTL    int      `xml:"TTL,omitempty"`
	Values []string `xml:"ResourceRecords>ResourceRecord>Value,omitempty"`
	Alias  *struct {
		DNSName string `xml:"DNSName"`
	} `xml:"AliasTarget,omitempty"`
}

type r53Page struct {
	Sets      []r53Set `xml:"ResourceRecordSets>ResourceRecordSet"`
	Truncated bool     `xml:"IsTruncated"`
	NextName  string   `xml:"NextRecordName"`
	NextType  string   `xml:"NextRecordType"`
	NextID    string   `xml:"NextRecordIdentifier"`
}

func (a *route53) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = xml.Marshal(body); err != nil {
			return err
		}
	}
	u := a.base + path
	if len(q) > 0 {
		u += "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
	}
	raw, err := apiCall(ctx, a.http, "Route 53", func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		awssig.Sign(req, payload, a.keyID, a.secret, "us-east-1", "route53", time.Now())
		return req, nil
	}, awsMessage)
	if err != nil || out == nil {
		return err
	}
	return xml.Unmarshal(raw, out)
}

// awsMessage finds the error text, wherever the answer puts it.
func awsMessage(body []byte) string {
	d := xml.NewDecoder(bytes.NewReader(body))
	var out []string
	for {
		tok, err := d.Token()
		if err != nil {
			return strings.Join(out, "; ")
		}
		if s, ok := tok.(xml.StartElement); ok && s.Name.Local == "Message" {
			var m string
			if d.DecodeElement(&m, &s) == nil && m != "" {
				out = append(out, m)
			}
		}
	}
}

func (a *route53) Verify(ctx context.Context) error {
	return a.do(ctx, "GET", "/hostedzone", url.Values{"maxitems": {"1"}}, nil, nil)
}

func (a *route53) Zones(ctx context.Context) ([]ZoneInfo, error) {
	var out []ZoneInfo
	for marker := ""; ; {
		q := url.Values{"maxitems": {"100"}}
		if marker != "" {
			q.Set("marker", marker)
		}
		var got struct {
			Zones []struct {
				ID      string `xml:"Id"`
				Name    string `xml:"Name"`
				Private bool   `xml:"Config>PrivateZone"`
			} `xml:"HostedZones>HostedZone"`
			Truncated bool   `xml:"IsTruncated"`
			Next      string `xml:"NextMarker"`
		}
		if err := a.do(ctx, "GET", "/hostedzone", q, nil, &got); err != nil {
			return nil, err
		}
		for _, z := range got.Zones {
			if z.Private {
				continue
			}
			id := strings.TrimPrefix(z.ID, "/hostedzone/")
			var one struct {
				NS []string `xml:"DelegationSet>NameServers>NameServer"`
			}
			if err := a.do(ctx, "GET", "/hostedzone/"+url.PathEscape(id), nil, nil, &one); err != nil {
				return nil, err
			}
			info := ZoneInfo{ID: id, Name: Fqdn(z.Name), Status: "active"}
			for _, ns := range one.NS {
				info.NameServers = append(info.NameServers, Fqdn(ns))
			}
			out = append(out, info)
		}
		if !got.Truncated {
			return out, nil
		}
		marker = got.Next
	}
}

// r53Name reads a name: Route 53 writes unusual bytes (* too) as \ooo.
func r53Name(n string) string {
	if strings.Contains(n, `\`) {
		n = txtUnquote(`"` + n + `"`)
	}
	return Fqdn(n)
}

func (s r53Set) records() []Record {
	name := r53Name(s.Name)
	if s.Alias != nil {
		// Shown, so that it is seen as in the way; changed only at Amazon.
		content := "ALIAS " + Fqdn(s.Alias.DNSName)
		return []Record{{ID: setID(name, s.Type, content), Type: s.Type, Name: name, Content: content, TTL: 1}}
	}
	var out []Record
	for _, v := range s.Values {
		r := fromZoneValue(Record{Type: s.Type, Name: name, TTL: s.TTL}, v, "")
		if s.Type == "CNAME" || s.Type == "NS" {
			r.Content = strings.TrimSuffix(r.Content, ".")
		}
		r.ID = setID(name, s.Type, r.Content)
		out = append(out, r)
	}
	return out
}

func (a *route53) Records(ctx context.Context, zone string) ([]Record, error) {
	var out []Record
	q := url.Values{}
	for {
		var got r53Page
		if err := a.do(ctx, "GET", "/hostedzone/"+url.PathEscape(zone)+"/rrset", q, nil, &got); err != nil {
			return nil, err
		}
		for _, s := range got.Sets {
			out = append(out, s.records()...)
		}
		if !got.Truncated {
			return out, nil
		}
		q = url.Values{"name": {got.NextName}, "type": {got.NextType}}
		if got.NextID != "" {
			q.Set("identifier", got.NextID)
		}
	}
}

// set reads one record set; nil when there is none.
func (a *route53) set(ctx context.Context, zone, name, typ string) (*r53Set, error) {
	var got r53Page
	q := url.Values{"name": {strings.Replace(name, "*", `\052`, 1) + "."}, "type": {typ}, "maxitems": {"1"}}
	if err := a.do(ctx, "GET", "/hostedzone/"+url.PathEscape(zone)+"/rrset", q, nil, &got); err != nil {
		return nil, err
	}
	// The answer starts at the name asked for, or at the next one.
	if len(got.Sets) == 0 || r53Name(got.Sets[0].Name) != name || got.Sets[0].Type != typ {
		return nil, nil
	}
	s := got.Sets[0]
	if s.Alias != nil {
		return nil, &Error{Provider: "Route 53", Message: name + " " + typ + " is an alias record: change it at Amazon"}
	}
	return &s, nil
}

func (a *route53) change(ctx context.Context, zone, action string, s r53Set) error {
	type change struct {
		Action string `xml:"Action"`
		Set    r53Set `xml:"ResourceRecordSet"`
	}
	body := struct {
		XMLName xml.Name `xml:"ChangeResourceRecordSetsRequest"`
		NS      string   `xml:"xmlns,attr"`
		Changes []change `xml:"ChangeBatch>Changes>Change"`
	}{NS: "https://route53.amazonaws.com/doc/2013-04-01/", Changes: []change{{action, s}}}
	return a.do(ctx, "POST", "/hostedzone/"+url.PathEscape(zone)+"/rrset/", nil, body, nil)
}

func (s *r53Set) find(content string) int {
	return slices.IndexFunc(s.records(), func(r Record) bool { return contentKey(r.Type, r.Content) == contentKey(r.Type, content) })
}

// put writes a value into its set, in place of old when that is given.
func (a *route53) put(ctx context.Context, zone string, r Record, old string) (Record, error) {
	cur, err := a.set(ctx, zone, r.Name, r.Type)
	if err != nil {
		return Record{}, err
	}
	s := r53Set{Name: r.Name + ".", Type: r.Type, TTL: 300}
	if cur != nil {
		s.TTL, s.Values = cur.TTL, slices.Clone(cur.Values)
	}
	if r.TTL > 1 {
		s.TTL = r.TTL
	}
	at := -1
	if old != "" {
		if cur == nil || cur.find(old) < 0 {
			return Record{}, &Error{Provider: "Route 53", Status: http.StatusNotFound, Message: "no such record"}
		}
		at = cur.find(old)
	} else if cur != nil {
		at = cur.find(r.Content)
	}
	if at >= 0 {
		s.Values[at] = zoneValue(r)
	} else {
		s.Values = append(s.Values, zoneValue(r))
	}
	if err := a.change(ctx, zone, "UPSERT", s); err != nil {
		return Record{}, err
	}
	r.TTL = s.TTL
	r.ID = setID(r.Name, r.Type, r.Content)
	return r, nil
}

func (a *route53) Create(ctx context.Context, zone string, r Record) (Record, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r.Type, r.Name, r.Proxied, r.Comment = normType(r.Type), Fqdn(r.Name), false, ""
	return a.put(ctx, zone, r, "")
}

func (a *route53) Update(ctx context.Context, zone, id string, r Record) (Record, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	name, typ, content, err := parseSetID("Route 53", id)
	if err != nil {
		return Record{}, err
	}
	r.Type, r.Name, r.Proxied, r.Comment = normType(r.Type), Fqdn(r.Name), false, ""
	if r.Name != name || r.Type != typ {
		made, err := a.put(ctx, zone, r, "")
		if err != nil {
			return Record{}, err
		}
		return made, a.delete(ctx, zone, name, typ, content)
	}
	return a.put(ctx, zone, r, content)
}

func (a *route53) Delete(ctx context.Context, zone, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	name, typ, content, err := parseSetID("Route 53", id)
	if err != nil {
		return err
	}
	return a.delete(ctx, zone, name, typ, content)
}

func (a *route53) delete(ctx context.Context, zone, name, typ, content string) error {
	cur, err := a.set(ctx, zone, name, typ)
	if err != nil {
		return err
	}
	if cur == nil || cur.find(content) < 0 {
		return &Error{Provider: "Route 53", Status: http.StatusNotFound, Message: "no such record"}
	}
	// A whole set is deleted exactly as it is; one value of several is
	// taken out of it.
	if len(cur.Values) == 1 {
		return a.change(ctx, zone, "DELETE", *cur)
	}
	i := cur.find(content)
	cur.Values = append(cur.Values[:i], cur.Values[i+1:]...)
	return a.change(ctx, zone, "UPSERT", *cur)
}
