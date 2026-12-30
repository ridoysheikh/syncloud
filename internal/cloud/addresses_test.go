package cloud

// Moving floating IPs, against a fake of each provider's API (Phase 30c).

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeHolder is the state every fake shares: which server holds the address.
type fakeHolder struct {
	mu     sync.Mutex
	holder string
	broken bool
}

func (f *fakeHolder) serve(t *testing.T, h http.HandlerFunc) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.broken {
			w.WriteHeader(401)
			io.WriteString(w, `{"error":"refused"}`)
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func reply(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }

func num(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// testAddresses: one address at server 101, which moves to server 102.
func testAddresses(t *testing.T, p AddressProvider, f *fakeHolder, scope string, configure bool) {
	t.Helper()
	ctx := context.Background()
	servers, err := p.Servers(ctx)
	if err != nil || len(servers) != 2 {
		t.Fatalf("servers: %+v %v", servers, err)
	}
	for i, id := range []string{"101", "102"} {
		s := servers[i]
		ip := netip.MustParseAddr("203.0.113." + strconv.Itoa(i+1))
		if s.ID != id || s.Scope != scope || len(s.IPs) != 1 || s.IPs[0] != ip {
			t.Fatalf("server %d: %+v", i, s)
		}
	}
	list := func() MovableAddress {
		t.Helper()
		as, err := p.Addresses(ctx)
		if err != nil || len(as) != 1 {
			t.Fatalf("addresses: %+v %v", as, err)
		}
		return as[0]
	}
	a := list()
	if a.ID == "" || a.IP != netip.MustParseAddr("198.51.100.7") || a.ServerID != "101" || a.Scope != scope || a.Configure != configure {
		t.Fatalf("address: %+v", a)
	}
	if err := p.Move(ctx, a.ID, "102"); err != nil {
		t.Fatalf("move: %v", err)
	}
	if a = list(); a.ServerID != "102" {
		t.Fatalf("after the move: %+v", a)
	}
	f.mu.Lock()
	f.broken = true
	f.mu.Unlock()
	if err := p.Move(ctx, a.ID, "101"); err == nil {
		t.Fatal("a refused call succeeded")
	}
	if _, err := p.Addresses(ctx); err == nil {
		t.Fatal("a refused list succeeded")
	}
}

func newAddresses(t *testing.T, typ string, c Config) AddressProvider {
	t.Helper()
	p, err := NewAddresses(typ, c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHetznerAddresses(t *testing.T) {
	f := &fakeHolder{holder: "101"}
	loc := map[string]any{"name": "fsn1", "network_zone": "eu-central"}
	base := f.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		server := func(id int, ip string) any {
			return map[string]any{"id": id, "name": "s" + strconv.Itoa(id), "public_net": map[string]any{"ipv4": map[string]any{"ip": ip}}, "location": loc}
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /servers":
			// One server a page.
			if r.URL.Query().Get("page") != "2" {
				reply(w, map[string]any{"servers": []any{server(101, "203.0.113.1")}, "meta": map[string]any{"pagination": map[string]any{"next_page": 2}}})
				return
			}
			reply(w, map[string]any{"servers": []any{server(102, "203.0.113.2")}, "meta": map[string]any{"pagination": map[string]any{"next_page": nil}}})
		case "GET /floating_ips":
			reply(w, map[string]any{"floating_ips": []any{map[string]any{"id": 7, "name": "web", "ip": "198.51.100.7", "type": "ipv4", "server": num(f.holder), "home_location": loc}}})
		case "POST /floating_ips/7/actions/assign":
			var in struct {
				Server int `json:"server"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			f.holder = strconv.Itoa(in.Server)
			reply(w, map[string]any{"action": map[string]any{"id": 5, "status": "running"}})
		case "GET /actions/5":
			reply(w, map[string]any{"action": map[string]any{"id": 5, "status": "success"}})
		default:
			w.WriteHeader(404)
		}
	})
	testAddresses(t, newAddresses(t, "hetzner", Config{Token: "tok", URL: base}), f, "eu-central", true)
}

func TestDigitalOceanAddresses(t *testing.T) {
	f := &fakeHolder{holder: "101"}
	base := f.serve(t, func(w http.ResponseWriter, r *http.Request) {
		droplet := func(id int, ip string) any {
			return map[string]any{"id": id, "name": "d" + strconv.Itoa(id), "region": map[string]any{"slug": "fra1"},
				"networks": map[string]any{"v4": []any{map[string]any{"type": "private", "ip_address": "10.0.0.1"}, map[string]any{"type": "public", "ip_address": ip}}}}
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /droplets":
			reply(w, map[string]any{"droplets": []any{droplet(101, "203.0.113.1"), droplet(102, "203.0.113.2")}, "links": map[string]any{}})
		case "GET /reserved_ips":
			reply(w, map[string]any{"reserved_ips": []any{map[string]any{"ip": "198.51.100.7", "region": map[string]any{"slug": "fra1"}, "droplet": map[string]any{"id": num(f.holder)}}}, "links": map[string]any{}})
		case "POST /reserved_ips/198.51.100.7/actions":
			var in struct {
				Type      string `json:"type"`
				DropletID int    `json:"droplet_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.Type != "assign" {
				t.Errorf("action %q", in.Type)
			}
			f.holder = strconv.Itoa(in.DropletID)
			w.WriteHeader(201)
			reply(w, map[string]any{"action": map[string]any{"id": 5, "status": "in-progress"}})
		case "GET /reserved_ips/198.51.100.7/actions/5":
			reply(w, map[string]any{"action": map[string]any{"id": 5, "status": "completed"}})
		default:
			w.WriteHeader(404)
		}
	})
	testAddresses(t, newAddresses(t, "digitalocean", Config{Token: "tok", URL: base}), f, "fra1", false)
}

func TestAWSAddresses(t *testing.T) {
	f := &fakeHolder{holder: "101"}
	base := f.serve(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") || !strings.Contains(auth, "/eu-central-1/ec2/aws4_request") {
			t.Errorf("auth %q", auth)
		}
		if r.PostForm.Get("Version") != "2016-11-15" {
			t.Errorf("version %q", r.PostForm.Get("Version"))
		}
		instance := func(id, ip string) string {
			return "<item><instancesSet><item><instanceId>" + id + "</instanceId><ipAddress>" + ip + "</ipAddress><tagSet><item><key>Name</key><value>i" + id + "</value></item></tagSet></item></instancesSet></item>"
		}
		switch r.PostForm.Get("Action") {
		case "DescribeInstances":
			if r.PostForm.Get("NextToken") == "" {
				io.WriteString(w, "<DescribeInstancesResponse><reservationSet>"+instance("101", "203.0.113.1")+"</reservationSet><nextToken>more</nextToken></DescribeInstancesResponse>")
				return
			}
			io.WriteString(w, "<DescribeInstancesResponse><reservationSet>"+instance("102", "203.0.113.2")+"</reservationSet></DescribeInstancesResponse>")
		case "DescribeAddresses":
			io.WriteString(w, "<DescribeAddressesResponse><addressesSet><item><publicIp>198.51.100.7</publicIp><allocationId>eipalloc-1</allocationId><instanceId>"+f.holder+"</instanceId></item></addressesSet></DescribeAddressesResponse>")
		case "AssociateAddress":
			if r.PostForm.Get("AllocationId") != "eipalloc-1" || r.PostForm.Get("AllowReassociation") != "true" {
				t.Errorf("form %v", r.PostForm)
			}
			f.holder = r.PostForm.Get("InstanceId")
			io.WriteString(w, "<AssociateAddressResponse><associationId>a</associationId></AssociateAddressResponse>")
		default:
			w.WriteHeader(400)
		}
	})
	testAddresses(t, newAddresses(t, "aws", Config{AccessKeyID: "AKIDEXAMPLE", SecretKey: "secret", Region: "eu-central-1", URL: base}), f, "eu-central-1", false)
}

func TestContaboAddresses(t *testing.T) {
	f := &fakeHolder{holder: "101"}
	base := f.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_ = r.ParseForm()
			if r.PostForm.Get("grant_type") != "password" || r.PostForm.Get("client_id") != "id" || r.PostForm.Get("password") != "pw" {
				t.Errorf("token form %v", r.PostForm)
			}
			reply(w, map[string]any{"access_token": "at", "expires_in": 300})
			return
		}
		if r.Header.Get("Authorization") != "Bearer at" || len(r.Header.Get("x-request-id")) != 36 {
			t.Errorf("headers %q %q", r.Header.Get("Authorization"), r.Header.Get("x-request-id"))
		}
		instance := func(id int, ip string) any {
			return map[string]any{"instanceId": id, "displayName": "c" + strconv.Itoa(id), "dataCenter": "European Union 1", "ipConfig": map[string]any{"v4": map[string]any{"ip": ip}}}
		}
		one := map[string]any{"page": 1, "totalPages": 1}
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/compute/instances":
			reply(w, map[string]any{"data": []any{instance(101, "203.0.113.1"), instance(102, "203.0.113.2")}, "_pagination": one})
		case "GET /v1/vips":
			vip := map[string]any{"vipId": "u-1", "dataCenter": "European Union 1", "v4": map[string]any{"ip": "198.51.100.7"}}
			if f.holder != "" {
				vip["resourceId"] = f.holder
			}
			reply(w, map[string]any{"data": []any{vip}, "_pagination": one})
		case "DELETE /v1/vips/198.51.100.7/instances/101":
			f.holder = ""
		case "POST /v1/vips/198.51.100.7/instances/102":
			if f.holder != "" {
				w.WriteHeader(409) // still assigned
				return
			}
			f.holder = "102"
			reply(w, map[string]any{"data": []any{}})
		default:
			w.WriteHeader(404)
		}
	})
	testAddresses(t, newAddresses(t, "contabo", Config{ClientID: "id", ClientSecret: "cs", Username: "u@example.com", Password: "pw", URL: base, AuthURL: base + "/token"}), f, "European Union 1", true)
}

func TestWebhookAddresses(t *testing.T) {
	f := &fakeHolder{holder: "101"}
	base := f.serve(t, func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		switch in["action"] {
		case "servers":
			reply(w, []any{map[string]any{"id": "101", "scope": "x", "ips": []string{"203.0.113.1"}}, map[string]any{"id": "102", "scope": "x", "ips": []string{"203.0.113.2"}}})
		case "addresses":
			reply(w, []any{map[string]any{"id": "a1", "ip": "198.51.100.7", "serverId": f.holder, "scope": "x", "configure": true}})
		case "move":
			f.holder = in["serverId"]
		default:
			w.WriteHeader(400)
		}
	})
	testAddresses(t, newAddresses(t, "webhook", Config{URL: base}), f, "x", true)
}

// AWS and Contabo only move addresses; a pool cannot create servers there.
func TestAddressOnlyProviders(t *testing.T) {
	aws := Config{AccessKeyID: "AKIDEXAMPLE000001", SecretKey: "0123456789abcdef", Region: "eu-central-1"}
	contabo := Config{ClientID: "id", ClientSecret: "cs", Username: "u@example.com", Password: "pw"}
	for typ, c := range map[string]Config{"aws": aws, "contabo": contabo} {
		// The summary is shown: it holds no secret.
		if s, err := c.Validate(typ); err != nil || strings.Contains(s, "0123456789abcdef") || strings.Contains(s, "pw") {
			t.Errorf("%s: %q %v", typ, s, err)
		}
		if _, err := New(typ, c); err == nil {
			t.Errorf("%s: a pool provider", typ)
		}
		if _, err := (Config{}).Validate(typ); err == nil {
			t.Errorf("%s: empty settings", typ)
		}
	}
	if _, err := (Config{AccessKeyID: "x", SecretKey: "y", Region: "evil.example/"}).Validate("aws"); err == nil {
		t.Error("a region that is not one")
	}
}
