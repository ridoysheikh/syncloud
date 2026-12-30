package edgecache

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// controller answers like the controller's /internal/traefik/config.
type controller struct {
	body   string
	full   string // the answer to full=1, when body is narrowed
	status int
	asked  string
}

func (c *controller) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.asked = r.URL.RequestURI()
	if c.full != "" && r.URL.Query().Get("full") == "" {
		w.Header().Set(NarrowedHeader, "1")
	}
	if r.Header.Get(TokenHeader) != "good" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if c.status != 0 {
		http.Error(w, "broken", c.status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if c.full != "" && r.URL.Query().Get("full") != "" {
		_, _ = io.WriteString(w, c.full)
		return
	}
	_, _ = io.WriteString(w, c.body)
}

type fixture struct {
	t    *testing.T
	ctl  *controller
	srv  *httptest.Server
	dir  string
	down bool
	c    *Cache
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, ctl: &controller{body: `{"http":{"v":1}}`}, dir: t.TempDir()}
	f.srv = httptest.NewServer(f.ctl)
	t.Cleanup(f.srv.Close)
	f.c = f.cache()
	return f
}

func (f *fixture) cache() *Cache {
	return &Cache{Dir: f.dir, Upstream: func() string {
		if f.down {
			return "http://127.0.0.1:1" // nothing listens
		}
		return f.srv.URL
	}}
}

func (f *fixture) get(query, token string) (int, string) {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodGet, "http://"+Addr+"/internal/traefik/config?"+query, nil)
	r.Header.Set(TokenHeader, token)
	w := httptest.NewRecorder()
	f.c.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func (f *fixture) want(query, token string, code int, body string) {
	f.t.Helper()
	got, gotBody := f.get(query, token)
	if got != code || (body != "" && gotBody != body) {
		f.t.Errorf("GET ?%s: %d %q, want %d %q", query, got, gotBody, code, body)
	}
}

func TestPassesThrough(t *testing.T) {
	f := newFixture(t)
	f.want("edge=e1", "good", 200, `{"http":{"v":1}}`)
	if f.ctl.asked != "/internal/traefik/config?edge=e1" {
		t.Errorf("asked %q", f.ctl.asked)
	}
	f.ctl.body = `{"http":{"v":2}}`
	f.want("edge=e1", "good", 200, `{"http":{"v":2}}`)
}

func TestServesTheSavedCopyWhenUpstreamIsDown(t *testing.T) {
	f := newFixture(t)
	f.want("edge=e1", "good", 200, "")
	f.ctl.body = `{"tcp":{}}`
	f.want("ports=1&edge=e1", "good", 200, "")
	f.down = true
	f.want("edge=e1", "good", 200, `{"http":{"v":1}}`)
	f.want("ports=1&edge=e1", "good", 200, `{"tcp":{}}`)
	f.c = f.cache() // the agent restarted
	f.want("edge=e1", "good", 200, `{"http":{"v":1}}`)
	f.want("edge=other", "good", 502, "")
}

func TestWrongTokenGetsNoSavedCopy(t *testing.T) {
	f := newFixture(t)
	f.want("edge=e1", "good", 200, "")
	f.down = true
	f.want("edge=e1", "bad", 403, "")
	f.want("edge=e1", "", 403, "")
}

func TestRefusalIsNotCached(t *testing.T) {
	f := newFixture(t)
	f.want("edge=e1", "good", 200, "")
	f.want("edge=e1", "bad", 403, "") // the controller refuses: passed on
	f.ctl.status = 500                // a broken controller counts as down
	f.want("edge=e1", "good", 200, `{"http":{"v":1}}`)
	f.down = true
	f.want("edge=e1", "good", 200, `{"http":{"v":1}}`)
}

func TestCopyIsPrivate(t *testing.T) {
	f := newFixture(t)
	f.want("edge=e1", "good", 200, "")
	var files int
	err := filepath.Walk(f.dir, func(path string, fi os.FileInfo, err error) error {
		if err != nil || path == f.dir {
			return err
		}
		want := os.FileMode(0o600) // it holds the certificates' keys
		if fi.IsDir() {
			want = 0o700
		} else {
			files++
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v", path, fi.Mode().Perm(), want)
		}
		return nil
	})
	if err != nil || files != 1 {
		t.Fatalf("%d files (%v)", files, err)
	}
}

func TestClearRemovesTheCopy(t *testing.T) {
	f := newFixture(t)
	f.want("edge=e1", "good", 200, "")
	if err := f.c.Clear(); err != nil {
		t.Fatal(err)
	}
	f.down = true
	f.want("edge=e1", "good", 502, "")
}

// A narrowed answer is served as it is, and the full one is kept: with the
// controller away nothing else would widen the list.
func TestNarrowedAnswerKeepsTheFullCopy(t *testing.T) {
	f := newFixture(t)
	f.ctl.body, f.ctl.full = `{"near":1}`, `{"all":1}`
	f.want("edge=e1", "good", 200, `{"near":1}`)
	f.want("edge=e1", "good", 200, `{"near":1}`)
	f.down = true
	f.want("edge=e1", "good", 200, `{"all":1}`)
}

// servers reads each service's server addresses out of a configuration.
func servers(t *testing.T, body, proto string) map[string][]string {
	t.Helper()
	var cfg map[string]struct {
		Services map[string]struct {
			LoadBalancer struct {
				Servers []struct{ URL, Address string }
			}
		}
	}
	if err := json.Unmarshal([]byte(body), &cfg); err != nil {
		t.Fatalf("%v in %q", err, body)
	}
	out := map[string][]string{}
	for name, s := range cfg[proto].Services {
		for _, x := range s.LoadBalancer.Servers {
			out[name] = append(out[name], x.URL+x.Address)
		}
	}
	return out
}

// With the controller away the saved copy lists every server and nothing else
// would take a dead one out: the node leaves out those that accept no
// connection twice in a row, but never all of a service's.
func TestSavedCopyLeavesOutDeadServers(t *testing.T) {
	listen := func(addr string) net.Listener {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	live := listen("127.0.0.1:0").Addr().String()
	gone := listen("127.0.0.1:0")
	dead := gone.Addr().String()
	gone.Close()

	f := newFixture(t)
	f.ctl.body = `{"http":{"services":{` +
		`"web":{"loadBalancer":{"servers":[{"url":"http://` + live + `"},{"url":"http://` + dead + `"}]}},` +
		`"down":{"loadBalancer":{"servers":[{"url":"http://127.0.0.1:1"},{"url":"http://127.0.0.1:2"}]}}}},` +
		`"tcp":{"services":{"db":{"loadBalancer":{"servers":[{"address":"` + live + `"},{"address":"` + dead + `"}]}}}}}`
	f.want("edge=e1", "good", 200, f.ctl.body) // the controller's answer is not touched
	f.down = true
	check := func(when string, web, db []string) {
		t.Helper()
		_, body := f.get("edge=e1", "good")
		h := servers(t, body, "http")
		if !slices.Equal(h["web"], web) || !slices.Equal(servers(t, body, "tcp")["db"], db) {
			t.Errorf("%s: web %v, db %v; want %v, %v", when, h["web"], servers(t, body, "tcp")["db"], web, db)
		}
		if len(h["down"]) != 2 {
			t.Errorf("%s: a service with no server left keeps its list, got %v", when, h["down"])
		}
	}
	both, bothDB := []string{"http://" + live, "http://" + dead}, []string{live, dead}
	check("one failed try", both, bothDB)
	check("two failed tries", []string{"http://" + live}, []string{live})
	listen(dead)
	check("it answers again", both, bothDB)
}
