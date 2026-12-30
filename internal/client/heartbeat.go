package client

import (
	"context"
	"time"
)

// Heartbeat is the address called while the platform is healthy; only its
// host is ever returned.
type Heartbeat struct {
	Configured  bool       `json:"configured"`
	Host        string     `json:"host,omitempty"`
	LastSuccess *time.Time `json:"lastSuccess,omitempty"`
	LastError   string     `json:"lastError,omitempty"`
}

const heartbeatPath = "/api/v1/settings/heartbeat"

func (c *Client) GetHeartbeat(ctx context.Context) (Heartbeat, error) {
	var out Heartbeat
	return out, c.Do(ctx, "GET", heartbeatPath, nil, &out)
}

func (c *Client) SetHeartbeat(ctx context.Context, url string) (Heartbeat, error) {
	var out Heartbeat
	return out, c.Do(ctx, "PUT", heartbeatPath, map[string]string{"url": url}, &out)
}

func (c *Client) DeleteHeartbeat(ctx context.Context) error {
	return c.Do(ctx, "DELETE", heartbeatPath, nil, nil)
}

// TestHeartbeat makes one call now; sendErr says why it was not answered.
func (c *Client) TestHeartbeat(ctx context.Context) (sendErr string, err error) {
	var out struct {
		Error string `json:"error"`
	}
	err = c.Do(ctx, "POST", heartbeatPath+"/test", nil, &out)
	return out.Error, err
}
