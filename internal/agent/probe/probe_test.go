package probe

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// The test is a TLS handshake: whatever certificate answers, the load
// balancer is up.
func TestProbeOpensTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	host, p, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(p)
	got := Do(context.Background(), &agentv1.ProbeRequest{RequestId: "1", Address: host, Port: uint32(port), ServerName: "shop.example.com"})
	if got.GetRequestId() != "1" || got.GetError() != "" || got.GetMilliseconds() <= 0 {
		t.Errorf("a TLS server: %v", got)
	}
	srv.Close()
	if got := Do(context.Background(), &agentv1.ProbeRequest{RequestId: "2", Address: host, Port: uint32(port)}); got.GetError() == "" {
		t.Error("nothing listens, yet no error")
	}
}
