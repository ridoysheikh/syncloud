package dns

// Every DNS provider against a strict fake of its API (Phase 30c).

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const longTXT = "v=DKIM1; k=rsa; p=MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEA0123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789"

// testProvider creates, lists, updates and deletes through p, then checks
// that a refused key and a full rate limit come back as such.
func testProvider(t *testing.T, p Provider, fail func(status int)) {
	t.Helper()
	apiBackoff = time.Millisecond // a throttled call is retried quickly here
	ctx := context.Background()
	if err := p.Verify(ctx); err != nil {
		t.Fatalf("verify: %v", err)
	}
	zones, err := p.Zones(ctx)
	if err != nil || len(zones) != 1 || zones[0].Name != "example.com" || zones[0].ID == "" || len(zones[0].NameServers) == 0 {
		t.Fatalf("zones: %+v %v", zones, err)
	}
	zone := zones[0].ID
	list := func() []string {
		t.Helper()
		rs, err := p.Records(ctx, zone)
		if err != nil {
			t.Fatalf("records: %v", err)
		}
		var out []string
		for _, r := range rs {
			if r.ID == "" {
				t.Fatalf("a record without an ID: %+v", r)
			}
			out = append(out, r.Type+" "+r.Name+" "+r.Content)
		}
		sort.Strings(out)
		return out
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("a new zone: %v", got)
	}
	want := []Record{
		{Type: "A", Name: "app.example.com", Content: "203.0.113.1"},
		{Type: "A", Name: "app.example.com", Content: "203.0.113.2"},
		{Type: "A", Name: "example.com", Content: "203.0.113.1"},
		{Type: "A", Name: "*.example.com", Content: "203.0.113.1"},
		{Type: "AAAA", Name: "app.example.com", Content: "2001:db8::1"},
		{Type: "CNAME", Name: "www.example.com", Content: "target.example.net"},
		{Type: "TXT", Name: "_acme-challenge.example.com", Content: `say "hi"; token`},
		{Type: "TXT", Name: "_acme-challenge.example.com", Content: longTXT},
	}
	made := map[string]Record{}
	var expect []string
	for _, r := range want {
		m, err := p.Create(ctx, zone, r)
		if err != nil {
			t.Fatalf("create %+v: %v", r, err)
		}
		if m.ID == "" || m.Name != r.Name || m.Content != r.Content {
			t.Fatalf("created %+v as %+v", r, m)
		}
		made[r.Type+" "+r.Name+" "+r.Content] = m
		expect = append(expect, r.Type+" "+r.Name+" "+r.Content)
	}
	sort.Strings(expect)
	if got := list(); !slices.Equal(got, expect) {
		t.Fatalf("after create:\n got %v\nwant %v", got, expect)
	}

	// Another TTL, then other data.
	a := made["A app.example.com 203.0.113.1"]
	a.TTL = 120
	a, err = p.Update(ctx, zone, a.ID, a)
	if err != nil {
		t.Fatalf("update the TTL: %v", err)
	}
	rs, _ := p.Records(ctx, zone)
	if i := slices.IndexFunc(rs, func(r Record) bool { return r.ID == a.ID }); i < 0 || rs[i].TTL != 120 {
		t.Fatalf("the TTL: %+v (id %q)", rs, a.ID)
	}
	a.Content = "203.0.113.3"
	a, err = p.Update(ctx, zone, a.ID, a)
	if err != nil {
		t.Fatalf("update the data: %v", err)
	}
	expect[slices.Index(expect, "A app.example.com 203.0.113.1")] = "A app.example.com 203.0.113.3"
	sort.Strings(expect)
	if got := list(); !slices.Equal(got, expect) {
		t.Fatalf("after update:\n got %v\nwant %v", got, expect)
	}
	made["A app.example.com 203.0.113.1"] = a

	// One value of two goes, the other stays; then all.
	if err := p.Delete(ctx, zone, made[`TXT _acme-challenge.example.com say "hi"; token`].ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got := list(); !slices.Contains(got, "TXT _acme-challenge.example.com "+longTXT) || len(got) != len(expect)-1 {
		t.Fatalf("after deleting one value: %v", got)
	}
	rs, _ = p.Records(ctx, zone)
	for _, r := range rs {
		if err := p.Delete(ctx, zone, r.ID); err != nil {
			t.Fatalf("delete %+v: %v", r, err)
		}
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("after deleting all: %v", got)
	}

	for _, status := range []int{401, 429} {
		fail(status)
		var perr *Error
		if _, err := p.Records(ctx, zone); !errors.As(err, &perr) || perr.Status != status || perr.Message == "" {
			t.Fatalf("%d: %v", status, err)
		}
	}
	fail(401)
	if err := p.Verify(ctx); err == nil {
		t.Fatal("a refused key passes verification")
	}
}

// failing answers every request with a status once set.
type failing struct {
	mu     sync.Mutex
	status int
	body   func(status int) string
}

func (f *failing) set(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
}

func (f *failing) wrap(h http.HandlerFunc) http.HandlerFunc {
	var mu sync.Mutex // the fakes keep state
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		status := f.status
		f.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			io.WriteString(w, f.body(status))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		h(w, r)
	}
}

func writeAny(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ── Hetzner ─────────────────────────────────────────────────────────────────

type hzSet struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	TTL     *int   `json:"ttl"`
	Records []struct {
		Value string `json:"value"`
	} `json:"records"`
}

func fakeHetzner(t *testing.T) (string, func(int)) {
	sets := map[string]*hzSet{}
	f := &failing{body: func(s int) string {
		return `{"error":{"code":"x","message":"status ` + strconv.Itoa(s) + `"}}`
	}}
	actions := 0
	action := func(w http.ResponseWriter, extra map[string]any) {
		actions++
		out := map[string]any{"action": map[string]any{"id": actions, "status": "running"}}
		for k, v := range extra {
			out[k] = v
		}
		writeAny(w, 201, out)
	}
	check := func(typ, value string) bool {
		switch typ {
		case "TXT":
			return strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`)
		case "CNAME":
			return strings.HasSuffix(value, ".")
		}
		return true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/zones", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		writeAny(w, 200, map[string]any{"zones": []any{map[string]any{"id": 42, "name": "example.com", "mode": "primary", "status": "ok",
			"authoritative_nameservers": map[string]any{"assigned": []string{"hydrogen.ns.hetzner.com."}}}},
			"meta": map[string]any{"pagination": map[string]any{"next_page": nil}}})
	})
	mux.HandleFunc("GET /v1/zones/example.com/rrsets", func(w http.ResponseWriter, r *http.Request) {
		var keys []string
		for k := range sets {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		// Two sets a page.
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		out, next := []*hzSet{}, any(nil)
		for i := (page - 1) * 2; i < len(keys) && len(out) < 2; i++ {
			out = append(out, sets[keys[i]])
		}
		if page*2 < len(keys) {
			next = page + 1
		}
		writeAny(w, 200, map[string]any{"rrsets": out, "meta": map[string]any{"pagination": map[string]any{"next_page": next}}})
	})
	mux.HandleFunc("GET /v1/zones/example.com/rrsets/{name}/{type}", func(w http.ResponseWriter, r *http.Request) {
		s := sets[r.PathValue("name")+"/"+r.PathValue("type")]
		if s == nil {
			writeAny(w, 404, map[string]any{"error": map[string]any{"code": "not_found", "message": "no such rrset"}})
			return
		}
		writeAny(w, 200, map[string]any{"rrset": s})
	})
	mux.HandleFunc("POST /v1/zones/example.com/rrsets", func(w http.ResponseWriter, r *http.Request) {
		var s hzSet
		_ = json.NewDecoder(r.Body).Decode(&s)
		k := s.Name + "/" + s.Type
		if sets[k] != nil || strings.HasSuffix(s.Name, ".") || strings.Contains(s.Name, "example.com") {
			writeAny(w, 422, map[string]any{"error": map[string]any{"code": "invalid_input", "message": "exists, or the name is not relative: " + s.Name}})
			return
		}
		for _, rec := range s.Records {
			if !check(s.Type, rec.Value) {
				writeAny(w, 422, map[string]any{"error": map[string]any{"code": "invalid_input", "message": "bad value " + rec.Value}})
				return
			}
		}
		sets[k] = &s
		action(w, map[string]any{"rrset": s})
	})
	mux.HandleFunc("POST /v1/zones/example.com/rrsets/{name}/{type}/actions/{action}", func(w http.ResponseWriter, r *http.Request) {
		k := r.PathValue("name") + "/" + r.PathValue("type")
		s := sets[k]
		if s == nil {
			writeAny(w, 404, map[string]any{"error": map[string]any{"code": "not_found", "message": "no such rrset"}})
			return
		}
		var body hzSet
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, rec := range body.Records {
			if !check(s.Type, rec.Value) {
				writeAny(w, 422, map[string]any{"error": map[string]any{"code": "invalid_input", "message": "bad value " + rec.Value}})
				return
			}
		}
		switch r.PathValue("action") {
		case "set_records":
			s.Records = body.Records
		case "add_records":
			s.Records = append(s.Records, body.Records...)
		case "remove_records":
			for _, gone := range body.Records {
				for i, rec := range s.Records {
					if rec.Value == gone.Value {
						s.Records = append(s.Records[:i], s.Records[i+1:]...)
						break
					}
				}
			}
			if len(s.Records) == 0 {
				delete(sets, k)
			}
		case "change_ttl":
			s.TTL = body.TTL
		}
		action(w, nil)
	})
	mux.HandleFunc("GET /v1/actions/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeAny(w, 200, map[string]any{"action": map[string]any{"status": "success"}})
	})
	srv := httptest.NewServer(f.wrap(mux.ServeHTTP))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1", f.set
}

// ── DigitalOcean ────────────────────────────────────────────────────────────

func fakeDigitalOcean(t *testing.T) (string, func(int)) {
	type rec struct {
		ID       int    `json:"id"`
		Type     string `json:"type"`
		Name     string `json:"name"`
		Data     string `json:"data"`
		TTL      int    `json:"ttl"`
		Priority *int   `json:"priority"`
	}
	var recs []*rec
	next := 0
	f := &failing{body: func(s int) string { return `{"id":"x","message":"status ` + strconv.Itoa(s) + `"}` }}
	store := func(w http.ResponseWriter, r *http.Request, into *rec) bool {
		in := *into
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Type == "CNAME" && in.Data != into.Data {
			if !strings.HasSuffix(in.Data, ".") {
				writeAny(w, 422, map[string]any{"id": "unprocessable_entity", "message": "Data needs to end with a dot (.)"})
				return false
			}
			in.Data = strings.TrimSuffix(in.Data, ".")
		}
		if strings.Contains(in.Name, "example.com") {
			writeAny(w, 422, map[string]any{"id": "unprocessable_entity", "message": "the name is relative to the domain"})
			return false
		}
		if in.TTL == 0 {
			in.TTL = 1800
		}
		*into = in
		return true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/domains", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		writeAny(w, 200, map[string]any{"domains": []any{map[string]any{"name": "example.com", "ttl": 1800}}, "links": map[string]any{}})
	})
	mux.HandleFunc("GET /v2/domains/example.com/records", func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		out, links := []*rec{}, map[string]any{}
		for i := (page - 1) * 3; i < len(recs) && len(out) < 3; i++ {
			out = append(out, recs[i])
		}
		if page*3 < len(recs) {
			links["pages"] = map[string]any{"next": "http://" + r.Host + "/v2/domains/example.com/records?per_page=200&page=" + strconv.Itoa(page+1)}
		}
		writeAny(w, 200, map[string]any{"domain_records": out, "links": links})
	})
	mux.HandleFunc("POST /v2/domains/example.com/records", func(w http.ResponseWriter, r *http.Request) {
		x := &rec{}
		if !store(w, r, x) {
			return
		}
		next++
		x.ID = next
		recs = append(recs, x)
		writeAny(w, 201, map[string]any{"domain_record": x})
	})
	find := func(r *http.Request) int {
		id, _ := strconv.Atoi(r.PathValue("id"))
		return slices.IndexFunc(recs, func(x *rec) bool { return x.ID == id })
	}
	mux.HandleFunc("PATCH /v2/domains/example.com/records/{id}", func(w http.ResponseWriter, r *http.Request) {
		if i := find(r); i >= 0 && store(w, r, recs[i]) {
			writeAny(w, 200, map[string]any{"domain_record": recs[i]})
		} else if i < 0 {
			writeAny(w, 404, map[string]any{"id": "not_found", "message": "no such record"})
		}
	})
	mux.HandleFunc("DELETE /v2/domains/example.com/records/{id}", func(w http.ResponseWriter, r *http.Request) {
		i := find(r)
		if i < 0 {
			writeAny(w, 404, map[string]any{"id": "not_found", "message": "no such record"})
			return
		}
		recs = append(recs[:i], recs[i+1:]...)
		w.WriteHeader(204)
	})
	srv := httptest.NewServer(f.wrap(mux.ServeHTTP))
	t.Cleanup(srv.Close)
	return srv.URL + "/v2", f.set
}

// ── Route 53 ────────────────────────────────────────────────────────────────

func fakeRoute53(t *testing.T) (string, func(int)) {
	type set struct {
		Name   string   `xml:"Name"`
		Type   string   `xml:"Type"`
		TTL    int      `xml:"TTL"`
		Values []string `xml:"ResourceRecords>ResourceRecord>Value"`
	}
	sets := map[string]set{}
	f := &failing{body: func(s int) string {
		return `<ErrorResponse><Error><Code>X</Code><Message>status ` + strconv.Itoa(s) + `</Message></Error></ErrorResponse>`
	}}
	send := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "text/xml")
		_ = xml.NewEncoder(w).Encode(v)
	}
	refuse := func(w http.ResponseWriter, msg string) {
		w.WriteHeader(400)
		io.WriteString(w, `<InvalidChangeBatch><Messages><Message>`+msg+`</Message></Messages></InvalidChangeBatch>`)
	}
	type zone struct {
		ID      string `xml:"Id"`
		Name    string `xml:"Name"`
		Private bool   `xml:"Config>PrivateZone"`
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /2013-04-01/hostedzone", func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") || !strings.Contains(auth, "/us-east-1/route53/aws4_request") || r.Header.Get("X-Amz-Date") == "" {
			t.Errorf("auth %q", auth)
		}
		send(w, struct {
			XMLName xml.Name `xml:"ListHostedZonesResponse"`
			Zones   []zone   `xml:"HostedZones>HostedZone"`
		}{Zones: []zone{{ID: "/hostedzone/Z1", Name: "example.com."}, {ID: "/hostedzone/Z2", Name: "internal.", Private: true}}})
	})
	mux.HandleFunc("GET /2013-04-01/hostedzone/Z1", func(w http.ResponseWriter, _ *http.Request) {
		send(w, struct {
			XMLName xml.Name `xml:"GetHostedZoneResponse"`
			NS      []string `xml:"DelegationSet>NameServers>NameServer"`
		}{NS: []string{"ns-1.awsdns-01.org"}})
	})
	mux.HandleFunc("GET /2013-04-01/hostedzone/Z1/rrset", func(w http.ResponseWriter, r *http.Request) {
		var keys []string
		for k := range sets {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		start := 0
		if n := r.URL.Query().Get("name"); n != "" {
			start = sort.SearchStrings(keys, n+" "+r.URL.Query().Get("type"))
		}
		out := struct {
			XMLName   xml.Name `xml:"ListResourceRecordSetsResponse"`
			Sets      []set    `xml:"ResourceRecordSets>ResourceRecordSet"`
			Truncated bool     `xml:"IsTruncated"`
			NextName  string   `xml:"NextRecordName,omitempty"`
			NextType  string   `xml:"NextRecordType,omitempty"`
		}{}
		for i := start; i < len(keys); i++ {
			if len(out.Sets) == 2 { // two sets a page
				out.Truncated, out.NextName, out.NextType = true, sets[keys[i]].Name, sets[keys[i]].Type
				break
			}
			out.Sets = append(out.Sets, sets[keys[i]])
		}
		send(w, out)
	})
	mux.HandleFunc("POST /2013-04-01/hostedzone/Z1/rrset/", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Changes []struct {
				Action string `xml:"Action"`
				Set    set    `xml:"ResourceRecordSet"`
			} `xml:"ChangeBatch>Changes>Change"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Errorf("body: %v", err)
		}
		for _, c := range in.Changes {
			s := c.Set
			// AWS answers with a dot and writes * as \052.
			s.Name = strings.Replace(strings.TrimSuffix(s.Name, ".")+".", "*", `\052`, 1)
			k := s.Name + " " + s.Type
			old, have := sets[k]
			for _, v := range s.Values {
				if s.Type == "TXT" && !strings.HasPrefix(v, `"`) {
					refuse(w, "TXT values are quoted: "+v)
					return
				}
				for _, part := range strings.Split(v, `" "`) {
					if s.Type == "TXT" && len(part) > 260 {
						refuse(w, "TXT string too long")
						return
					}
				}
			}
			switch c.Action {
			case "CREATE":
				if have {
					refuse(w, "it already exists")
					return
				}
				sets[k] = s
			case "UPSERT":
				sets[k] = s
			case "DELETE":
				if !have || old.TTL != s.TTL || !slices.Equal(old.Values, s.Values) {
					refuse(w, "the values do not match")
					return
				}
				delete(sets, k)
			default:
				refuse(w, "unknown action")
				return
			}
		}
		send(w, struct {
			XMLName xml.Name `xml:"ChangeResourceRecordSetsResponse"`
		}{})
	})
	srv := httptest.NewServer(f.wrap(mux.ServeHTTP))
	t.Cleanup(srv.Close)
	return srv.URL + "/2013-04-01", f.set
}

// ── webhook ─────────────────────────────────────────────────────────────────

func fakeWebhook(t *testing.T) (string, func(int)) {
	mem := NewMem("example.com")
	f := &failing{body: func(s int) string { return `{"error":"status ` + strconv.Itoa(s) + `"}` }}
	h := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		stamp := r.Header.Get("X-SynCloud-Timestamp")
		at, _ := strconv.ParseInt(stamp, 10, 64)
		if r.Header.Get("X-SynCloud-Signature") != WebhookSignature("s3cret", stamp, body) || time.Since(time.Unix(at, 0)).Abs() > time.Minute {
			writeAny(w, 401, map[string]any{"error": "bad signature"})
			return
		}
		var in WebhookRequest
		if err := json.Unmarshal(body, &in); err != nil {
			t.Errorf("body: %v", err)
		}
		ctx := r.Context()
		var out WebhookResponse
		var err error
		switch in.Action {
		case "verify":
		case "zones":
			out.Zones, err = mem.Zones(ctx)
		case "records":
			out.Records, err = mem.Records(ctx, in.ZoneID)
		case "create", "update":
			var rec Record
			if in.Action == "create" {
				rec, err = mem.Create(ctx, in.ZoneID, *in.Record)
			} else {
				rec, err = mem.Update(ctx, in.ZoneID, in.ID, *in.Record)
			}
			out.Record = &rec
		case "delete":
			err = mem.Delete(ctx, in.ZoneID, in.ID)
		}
		if err != nil {
			writeAny(w, 400, map[string]any{"error": err.Error()})
			return
		}
		writeAny(w, 200, out)
	}
	srv := httptest.NewServer(f.wrap(h))
	t.Cleanup(srv.Close)
	return srv.URL + "/dns", f.set
}

// providerCases are every provider type the service builds, with a fake.
var providerCases = []struct {
	typ, token string
	fake       func(t *testing.T) (base string, fail func(int))
	wire       func(s *Service, base string) string // returns the token
}{
	{"hetzner", "tok", fakeHetzner, func(s *Service, base string) string { s.HetznerBase = base; return "tok" }},
	{"digitalocean", "tok", fakeDigitalOcean, func(s *Service, base string) string { s.DigitalOceanBase = base; return "tok" }},
	{"route53", "AKIDEXAMPLE:secretkey", fakeRoute53, func(s *Service, base string) string { s.Route53Base = base; return "AKIDEXAMPLE:secretkey" }},
	{"webhook", "", fakeWebhook, func(_ *Service, base string) string { return base + " s3cret" }},
}

func TestProviders(t *testing.T) {
	for _, c := range providerCases {
		t.Run(c.typ, func(t *testing.T) {
			base, fail := c.fake(t)
			s := &Service{}
			token := c.wire(s, base)
			p, err := s.build(c.typ, token)
			if err != nil {
				t.Fatal(err)
			}
			testProvider(t, p, fail)
		})
	}
}

// Wildcard certificates (DNS-01) need nothing more from a provider: the
// challenge records go through the same calls, two at one name.
func TestChallengeThroughEveryProvider(t *testing.T) {
	ctx := context.Background()
	for _, c := range providerCases {
		t.Run(c.typ, func(t *testing.T) {
			base, _ := c.fake(t)
			s := newSvc(t, NewMem("example.com"))
			s.Factory = s.build
			token := c.wire(s, base)
			p, err := s.AddProvider(ctx, c.typ, c.typ, token)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.AddZone(ctx, AddZoneInput{Name: "example.com", ProviderID: p.ID}); err != nil {
				t.Fatal(err)
			}
			one, err := s.PutTXT(ctx, "_acme-challenge.example.com", "token-one")
			if err != nil {
				t.Fatal(err)
			}
			two, err := s.PutTXT(ctx, "_acme-challenge.example.com", "token-two")
			if err != nil {
				t.Fatal(err)
			}
			rs, err := s.Records(ctx, "example.com", RecordFilter{Type: "TXT"})
			if err != nil || len(rs) != 2 {
				t.Fatalf("both values answer: %+v %v", rs, err)
			}
			for _, id := range []string{one, two} {
				if err := s.DeleteTXT(ctx, "_acme-challenge.example.com", id); err != nil {
					t.Fatal(err)
				}
			}
			if rs, _ := s.Records(ctx, "example.com", RecordFilter{Type: "TXT"}); len(rs) != 0 {
				t.Fatalf("cleaned up: %+v", rs)
			}
		})
	}
}

func TestWebhookURLMustBeSafe(t *testing.T) {
	s := &Service{}
	for _, token := range []string{"http://hooks.example.com/dns s3cret", "https://hooks.example.com/dns", "s3cret", "ftp://x/y s3cret"} {
		if _, err := s.build("webhook", token); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", token, err)
		}
	}
	for _, token := range []string{"https://hooks.example.com/dns s3cret", "http://10.0.0.5:8080/dns s3cret"} {
		if _, err := s.build("webhook", token); err != nil {
			t.Errorf("%q: %v", token, err)
		}
	}
	if _, err := s.build("route53", "only-one-part"); !errors.Is(err, ErrInvalid) {
		t.Errorf("route53 needs a key ID and a secret: %v", err)
	}
}
