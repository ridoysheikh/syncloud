package dbs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// etcdFake answers like HTTP servers; status 0 means nothing answers there.
type etcdFake func(host, path string) (int, string)

func (f etcdFake) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body := f(r.URL.Hostname(), r.URL.Path)
	if code == 0 {
		return nil, errors.New("connection refused")
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
}

// The controller remembers that authentication is on. An etcd that lost its
// data has it off, and must get it (and the users) again.
func TestEtcdThatLostItsDataGetsAuthAgain(t *testing.T) {
	cases := []struct {
		name, answer string
		forgotten    bool
	}{
		{"auth is off", "etcdserver: authentication is not enabled", true},
		{"wrong password", "etcdserver: authentication failed, invalid user ID or password", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			m, now := testManager(t, true)
			old := etcdHTTP.Transport
			t.Cleanup(func() { etcdHTTP.Transport = old })
			etcdHTTP.Transport = etcdFake(func(_, path string) (int, string) {
				if path == "/v3/auth/authenticate" {
					return 400, `{"message":"` + c.answer + `"}`
				}
				return 200, `{}`
			})
			mb := store.EtcdMember{ID: EtcdPrefix + "1", NodeID: "node_1", State: store.TaskPending,
				Cluster: "e0=" + etcdPeerURL(0), NewCluster: true, CreatedAt: now}
			if err := m.st.CreateEtcdMember(ctx, mb); err != nil {
				t.Fatal(err)
			}
			mb.State, mb.IP = store.TaskRunning, "10.0.0.2"
			if err := m.st.UpdateEtcdMember(ctx, mb, now); err != nil {
				t.Fatal(err)
			}
			if err := m.st.SetSetting(ctx, etcdAuthKey, "1"); err != nil {
				t.Fatal(err)
			}
			m.etcdUsers["db_x"] = true

			err := m.etcdCall(ctx, "cluster/member/list", map[string]any{}, nil)
			v, _, _ := m.st.GetSetting(ctx, etcdAuthKey)
			if c.forgotten {
				if err != nil || v == "1" || len(m.etcdUsers) != 0 {
					t.Errorf("err %v, setting %q, users %v", err, v, m.etcdUsers)
				}
			} else if err == nil || v != "1" || len(m.etcdUsers) != 1 {
				t.Errorf("err %v, setting %q, users %v", err, v, m.etcdUsers)
			}
		})
	}
}

// With more than one member, one that says authentication is off can be a
// stray that started on an empty disk beside the real cluster. Trusting it
// would remove the real members and their data.
func TestStrayEtcdDoesNotTakeOver(t *testing.T) {
	const off = `{"message":"etcdserver: authentication is not enabled"}`
	cases := []struct {
		name      string
		other     string // the second member: signs-in | silent | not-running | off
		ok        bool
		forgotten bool
	}{
		{"the other signs in", "signs-in", true, false},
		{"the other is silent", "silent", false, false},
		{"the other is not running", "not-running", false, false},
		{"every member says off", "off", true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			m, now := testManager(t, true)
			old := etcdHTTP.Transport
			t.Cleanup(func() { etcdHTTP.Transport = old })
			etcdHTTP.Transport = etcdFake(func(host, path string) (int, string) {
				signIn := path == "/v3/auth/authenticate"
				if host == "10.0.0.2" || c.other == "off" {
					if signIn {
						return 400, off
					}
					return 200, `{"from":"stray"}`
				}
				switch {
				case c.other == "silent":
					return 0, ""
				case signIn:
					return 200, `{"token":"t"}`
				}
				return 200, `{"from":"real"}`
			})
			for i, ip := range []string{"10.0.0.2", "10.0.0.3"} {
				mb := store.EtcdMember{ID: EtcdPrefix + ip, Ordinal: i, NodeID: "node_1", State: store.TaskPending,
					Cluster: "e0=" + etcdPeerURL(0), CreatedAt: now}
				if err := m.st.CreateEtcdMember(ctx, mb); err != nil {
					t.Fatal(err)
				}
				mb.State, mb.IP = store.TaskRunning, ip
				if i == 1 && c.other == "not-running" {
					mb.State = store.TaskExited
				}
				if err := m.st.UpdateEtcdMember(ctx, mb, now); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.st.SetSetting(ctx, etcdAuthKey, "1"); err != nil {
				t.Fatal(err)
			}
			m.etcdUsers["db_x"] = true

			var out struct{ From string }
			err := m.etcdCall(ctx, "cluster/member/list", map[string]any{}, &out)
			v, _, _ := m.st.GetSetting(ctx, etcdAuthKey)
			if (err == nil) != c.ok || (v != "1") != c.forgotten || (len(m.etcdUsers) == 0) != c.forgotten {
				t.Errorf("err %v, setting %q, users %v", err, v, m.etcdUsers)
			}
			if c.other == "signs-in" && out.From != "real" {
				t.Errorf("answered by %q", out.From)
			}
		})
	}
}
