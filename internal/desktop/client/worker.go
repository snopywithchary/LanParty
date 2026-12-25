package client

import (
	"context"
	"encoding/json"
	"regexp"
)

var workerDeviceID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

// Worker is private to the desktop's opt-in summary runner. The normal UI
// channel cannot claim a lease, and a summary runner cannot publish a post.
func (c *Client) Worker(ctx context.Context, action string, data json.RawMessage) (json.RawMessage, error) {
	var req struct {
		Device    string          `json:"device"`
		Available *bool           `json:"available,omitempty"`
		ID        string          `json:"id,omitempty"`
		Lease     string          `json:"lease,omitempty"`
		Result    json.RawMessage `json:"result,omitempty"`
	}
	if json.Unmarshal(data, &req) != nil || !workerDeviceID.MatchString(req.Device) {
		return nil, invalid
	}
	switch action {
	case "worker.heartbeat":
		if req.Available == nil {
			return nil, invalid
		}
	case "job.claim", "job.renew", "job.complete", "job.fail":
		if req.ID == "" || req.Lease == "" {
			return nil, invalid
		}
	default:
		return nil, invalid
	}
	c.mu.Lock()
	e := c.current
	c.mu.Unlock()
	if e == nil {
		return nil, offline
	}
	return e.call(ctx, action, encode(req))
}
