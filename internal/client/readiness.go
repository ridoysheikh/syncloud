package client

import (
	"context"
	"net/url"
)

// Finding is one weak point of the cluster.
type Finding struct {
	Key      string `json:"key"`
	Severity string `json:"severity"` // outage | degraded | advice
	Title    string `json:"title"`
	Why      string `json:"why"`
	Fix      string `json:"fix"`
	Link     string `json:"link"`
	Project  string `json:"project,omitempty"`
	Accepted bool   `json:"accepted,omitempty"`
}

func (c *Client) GetReadiness(ctx context.Context) ([]Finding, error) {
	var out struct {
		Findings []Finding `json:"findings"`
	}
	return out.Findings, c.Do(ctx, "GET", "/api/v1/readiness", nil, &out)
}

// AcceptRisk leaves a finding as it is: no alert until it gets worse.
func (c *Client) AcceptRisk(ctx context.Context, key string) error {
	return c.Do(ctx, "PUT", "/api/v1/readiness/accepted", map[string]string{"key": key}, nil)
}

func (c *Client) UnacceptRisk(ctx context.Context, key string) error {
	return c.Do(ctx, "DELETE", "/api/v1/readiness/accepted?key="+url.QueryEscape(key), nil, nil)
}
