package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A service file reaches the controller as written, and --port can put a
// port on the node's IP.
func TestServicePortCommands(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			body, _ := io.ReadAll(r.Body)
			sent = map[string]any{}
			_ = json.Unmarshal(body, &sent)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	t.Setenv(EnvConfigDir, t.TempDir())
	t.Setenv(EnvProfile, "")
	t.Setenv(EnvEndpoint, srv.URL)
	t.Setenv(EnvKeyID, "")
	t.Setenv(EnvSecret, "")
	t.Setenv(EnvSessionToken, "")
	t.Setenv(EnvToken, "sc_test")

	asJSON := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	run(t, `{"name":"turn","image":"coturn/coturn","network":"host","ports":[{"container":49160,"end":49200,"protocol":"udp"}]}`,
		"services", "apply", "-f", "-", "-p", "shop")
	if got, want := asJSON(sent), `{"image":"coturn/coturn","network":"host","ports":[{"container":49160,"end":49200,"protocol":"udp"}]}`; got != want {
		t.Errorf("apply sent %s", got)
	}

	run(t, "", "services", "run", "web", "-p", "shop", "--image", "app:1",
		"--port", "8080", "--port", "3478/udp@node", "--port", "49160-49200/udp@node", "--port", "3000:80@node")
	if got, want := asJSON(sent["ports"]), `[{"container":8080,"protocol":"http"},{"container":3478,"nodeIP":true,"protocol":"udp"},{"container":49160,"end":49200,"nodeIP":true,"protocol":"udp"},{"container":80,"hostPort":3000,"nodeIP":true,"protocol":"tcp"}]`; got != want {
		t.Errorf("run sent %s", got)
	}
}
