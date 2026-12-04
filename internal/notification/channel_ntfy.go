package notification

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/config"
)

// ntfyChannel is the ntfy channel: JSON publish mode (POST {server}/, the body carries the topic),
// to avoid the encoding problem of putting a UTF-8 title into an HTTP header.
type ntfyChannel struct {
	cfg    *config.NtfyConfig
	client *http.Client
}

func newNtfyChannel(cfg *config.NtfyConfig) *ntfyChannel {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &ntfyChannel{
		cfg:    cfg,
		client: &http.Client{Timeout: timeout},
	}
}

func (c *ntfyChannel) Name() string   { return "ntfy" }
func (c *ntfyChannel) Target() string { return c.cfg.Topic }

// ntfyPriority derives the ntfy priority from the notification level (1 low – 5 urgent); when the config sets it explicitly, the config wins
func (c *ntfyChannel) priority(n *Notification) string {
	if c.cfg.Priority != "" {
		return c.cfg.Priority
	}
	switch n.Level {
	case "error":
		return "high"
	case "warning":
		return "default"
	default:
		return "low"
	}
}

func (c *ntfyChannel) Send(ctx context.Context, n *Notification) error {
	body := map[string]interface{}{
		"topic":    c.cfg.Topic,
		"title":    n.Title,
		"message":  n.Message,
		"priority": c.priority(n),
		"tags":     []string{n.Level, "cockpit"},
	}
	data, err := jsonMarshal(body)
	if err != nil {
		return fmt.Errorf("marshal ntfy payload: %w", err)
	}

	url := strings.TrimSuffix(c.cfg.Server, "/") + "/"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected status code %d", resp.StatusCode)
	}
	return nil
}
