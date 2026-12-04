package notification

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/storage"
)

// jsonMarshalFn is the storage for the marshal injection point. It uses atomic.Pointer instead of a
// bare var: dispatch/SendNonBlocking's background goroutines read concurrently while tests write on
// injection, and a bare global once raced with a late goroutine under -race (root cause of the CI Test failure).
var jsonMarshalFn atomic.Pointer[func(v interface{}) ([]byte, error)]

func init() {
	m := json.Marshal
	jsonMarshalFn.Store(&m)
}

// jsonMarshal is the injection point: struct serialization never fails, the error branch exists only for test coverage.
func jsonMarshal(v interface{}) ([]byte, error) {
	return (*jsonMarshalFn.Load())(v)
}

// Client is the Herald notification client
type Client struct {
	config     *config.NotificationConfig
	httpClient *http.Client
}

// NewClient creates a new notification client
func NewClient(cfg *config.NotificationConfig) *Client {
	if cfg == nil {
		return nil
	}

	timeout := 10 * time.Second
	if cfg.Herald != nil && cfg.Herald.Timeout > 0 {
		timeout = cfg.Herald.Timeout
	}

	return &Client{
		config: cfg,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

// SendEvent sends an event to Herald
func (c *Client) SendEvent(ctx context.Context, event *Event) error {
	if c == nil || c.config == nil || c.config.Herald == nil {
		return fmt.Errorf("client or herald config is nil")
	}

	if event == nil {
		return nil
	}

	if c.config.Herald.BaseURL == "" {
		return fmt.Errorf("herald base URL is empty")
	}

	// build the request body
	reqBody := map[string]interface{}{
		"type":   event.Type,
		"labels": event.Labels,
	}

	jsonData, err := jsonMarshal(reqBody)
	if err != nil {
		return fmt.Errorf("marshal event: %w", err)
	}

	// create the request
	url := c.config.Herald.BaseURL + "/api/v1/events"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(jsonData))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	// send the request
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()

	// check the response
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("unexpected status code %d: %s", resp.StatusCode, string(body))
	}

	return nil
}

// SendAlert converts an Alert into an event and sends it
func (c *Client) SendAlert(ctx context.Context, alert *storage.Alert) error {
	if c == nil || c.config == nil {
		return fmt.Errorf("client or config is nil")
	}

	event := AlertToEvent(alert, c.config)
	if event == nil {
		return nil // event does not need to be sent
	}

	return c.SendEvent(ctx, event)
}

// IsEnabled reports whether notifications are enabled
func (c *Client) IsEnabled() bool {
	return c != nil && c.config != nil && c.config.Enabled
}

// IsEventEnabled reports whether a specific event type is enabled
func (c *Client) IsEventEnabled(eventType string) bool {
	if !c.IsEnabled() {
		return false
	}

	for _, eventCfg := range c.config.Events {
		if eventCfg.Type == eventType {
			return eventCfg.Enabled
		}
	}

	return false
}

// SendAlertNonBlocking sends alerts non-blocking (for asynchronous scenarios)
func SendAlertNonBlocking(client *Client, alert *storage.Alert, cfg *config.NotificationConfig) {
	if client == nil || !client.IsEnabled() {
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if err := client.SendAlert(ctx, alert); err != nil {
			log.Printf("[notification] failed to send alert: %v", err)
		}
	}()
}
