package notification

import (
	"context"
	"fmt"
)

// heraldChannel adapts the existing Herald service as a channel: it reuses Client.SendEvent,
// and the request body {type, labels} is fully consistent with the historical behavior.
type heraldChannel struct {
	client *Client
	target string
}

func (h *heraldChannel) Name() string   { return "herald" }
func (h *heraldChannel) Target() string { return targetHost(h.target) }

func (h *heraldChannel) Send(ctx context.Context, n *Notification) error {
	if h.client == nil {
		return errChannelNotConfigured("herald")
	}
	return h.client.SendEvent(ctx, &Event{
		Type:   n.EventType,
		Labels: notificationLabels(n),
	})
}

// errChannelNotConfigured is the unified error for a missing channel configuration
func errChannelNotConfigured(name string) error {
	return fmt.Errorf("%s channel not configured", name)
}
