// Package probe tests a load balancer from this node (Phase 30c).
package probe

import (
	"context"
	"crypto/tls"
	"net"
	"strconv"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// Feature is in Hello.features of agents that test addresses.
const Feature = "probe"

const timeout = 3 * time.Second

// Do opens TLS to the address. It asks whether something answers, not who:
// the certificate is not checked.
func Do(ctx context.Context, req *agentv1.ProbeRequest) *agentv1.ProbeReply {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reply := &agentv1.ProbeReply{RequestId: req.GetRequestId()}
	d := tls.Dialer{Config: &tls.Config{ServerName: req.GetServerName(), InsecureSkipVerify: true}}
	start := time.Now()
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(req.GetAddress(), strconv.Itoa(int(req.GetPort()))))
	if err != nil {
		reply.Error = err.Error()
		return reply
	}
	conn.Close()
	reply.Milliseconds = float64(time.Since(start).Microseconds()) / 1000
	return reply
}
