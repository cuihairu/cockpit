// Service multi-channel notification fan-out (probe-test enhancement, see
// docs/guide/probe-enhance-design.md): channel-agnostic Notification payload +
// Channel interface + a channel list built from config; event gating follows
// cfg.Events whitelist semantics (unconfigured event types are not sent),
// matching Client.IsEventEnabled.
package notification

import (
	"context"
	"log"
	"net/url"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/storage"
)

// EventTest test notification event type (bypasses the whitelist, always delivered to all channels)
const EventTest = "test"

// Notification channel-agnostic notification payload
type Notification struct {
	EventType    string    `json:"event_type"` // service.down / service.up / certificate.expired ...
	Title        string    `json:"title"`
	Message      string    `json:"message"`
	Level        string    `json:"level"` // info / warning / error
	ResourceType string    `json:"resource_type,omitempty"`
	ResourceID   string    `json:"resource_id,omitempty"`
	Time         time.Time `json:"time"`
}

// Channel a single notification channel
type Channel interface {
	// Name channel type name (herald / ntfy / webhook / telegram)
	Name() string
	// Target target summary (no token/secret credentials, safe to echo to the frontend)
	Target() string
	// Send deliver one notification; implementations need a short timeout and no retries
	Send(ctx context.Context, n *Notification) error
}

// SendResult per-channel delivery result
type SendResult struct {
	Channel string `json:"channel"`
	Target  string `json:"target,omitempty"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

// Service multi-channel notification service
type Service struct {
	cfg      *config.NotificationConfig
	channels []Channel
	// ctx/cancel lifecycle context: background async-delivery goroutines derive
	// from it, and Close cancels it and waits for all in-flight deliveries to
	// exit (S8), so goroutines do not outlive dependencies shutting down (e.g. DB/service).
	ctx    context.Context
	cancel context.CancelFunc
	// mu guards wg.Add and closed: once Close begins no new deliveries are
	// accepted, and Add and Wait never run concurrently (WaitGroup contract).
	mu     sync.Mutex
	wg     sync.WaitGroup
	closed bool
}

// NewService builds the notification service from config; returns a no-delivery empty service when cfg is nil or disabled.
func NewService(cfg *config.NotificationConfig) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{cfg: cfg, ctx: ctx, cancel: cancel}
	if cfg == nil || !cfg.Enabled {
		return s
	}
	if cfg.Herald != nil && cfg.Herald.BaseURL != "" {
		if c := NewClient(cfg); c != nil {
			s.channels = append(s.channels, &heraldChannel{client: c, target: cfg.Herald.BaseURL})
		}
	}
	for _, nc := range cfg.Ntfy {
		if nc != nil && nc.Server != "" && nc.Topic != "" {
			s.channels = append(s.channels, newNtfyChannel(nc))
		}
	}
	for _, wc := range cfg.Webhook {
		if wc != nil && wc.URL != "" {
			s.channels = append(s.channels, newWebhookChannel(wc))
		}
	}
	for _, tc := range cfg.Telegram {
		if tc != nil && tc.BotToken != "" && tc.ChatID != "" {
			s.channels = append(s.channels, newTelegramChannel(tc))
		}
	}
	return s
}

// Enabled whether the service is enabled and has usable channels
func (s *Service) Enabled() bool {
	return s != nil && s.cfg != nil && s.cfg.Enabled && len(s.channels) > 0
}

// ChannelSummaries enabled channel list (Name + target summary, no credentials)
func (s *Service) ChannelSummaries() []SendResult {
	if s == nil {
		return nil
	}
	out := make([]SendResult, 0, len(s.channels))
	for _, ch := range s.channels {
		out = append(out, SendResult{Channel: ch.Name(), Target: ch.Target(), OK: true})
	}
	return out
}

// IsEventEnabled event whitelist filter: only types explicitly enabled in cfg.Events are delivered
func (s *Service) IsEventEnabled(eventType string) bool {
	if !s.Enabled() {
		return false
	}
	for _, eventCfg := range s.cfg.Events {
		if eventCfg != nil && eventCfg.Type == eventType {
			return eventCfg.Enabled
		}
	}
	return false
}

// SendAll synchronously fans out to all channels (event whitelist first), returning per-channel results
func (s *Service) SendAll(ctx context.Context, n *Notification) []SendResult {
	if s == nil || n == nil || !s.Enabled() {
		return nil
	}
	if !s.IsEventEnabled(n.EventType) {
		return nil
	}
	return s.dispatch(ctx, n)
}

// TestAll sends a test notification to all channels (bypassing the event whitelist), returning per-channel results
func (s *Service) TestAll(ctx context.Context) []SendResult {
	if s == nil || !s.Enabled() {
		return nil
	}
	return s.dispatch(ctx, &Notification{
		EventType: EventTest,
		Title:     "Cockpit 测试通知",
		Message:   "如果你看到这条消息，说明该通知渠道配置正确。",
		Level:     "info",
		Time:      time.Now(),
	})
}

// SendNonBlocking async delivery (event whitelist first), only logs failures (for alert/probe and other async scenarios)
func (s *Service) SendNonBlocking(n *Notification) {
	if s == nil || n == nil || !s.Enabled() {
		return
	}
	if !s.IsEventEnabled(n.EventType) {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
		defer cancel()
		for _, r := range s.dispatch(ctx, n) {
			if !r.OK {
				log.Printf("[notification] channel %s (%s) send failed: %s", r.Channel, r.Target, r.Error)
			}
		}
	}()
}

// Close cancels the lifecycle context and waits for all in-flight async deliveries to exit (S8).
// Idempotent; nil receiver safe.
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	s.wg.Wait()
}

// SendAlertNonBlocking converts a storage-layer Alert to a Notification then delivers it asynchronously.
// The event type reuses getAlertEventType's derivation (matching the Client.SendAlert path).
func (s *Service) SendAlertNonBlocking(alert *storage.Alert) {
	if s == nil || alert == nil || !s.Enabled() {
		return
	}
	n := AlertToNotification(alert)
	if n == nil || n.EventType == "" {
		return
	}
	s.SendNonBlocking(n)
}

// dispatch concurrently fans out to all channels, ignoring event filtering (done by the caller)
func (s *Service) dispatch(ctx context.Context, n *Notification) []SendResult {
	results := make([]SendResult, 0, len(s.channels))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, ch := range s.channels {
		wg.Add(1)
		go func(ch Channel) {
			defer wg.Done()
			sendCtx := ctx
			if _, ok := ctx.Deadline(); !ok {
				var cancel context.CancelFunc
				sendCtx, cancel = context.WithTimeout(ctx, 15*time.Second)
				defer cancel()
			}
			err := ch.Send(sendCtx, n)
			r := SendResult{Channel: ch.Name(), Target: ch.Target(), OK: err == nil}
			if err != nil {
				r.Error = err.Error()
			}
			mu.Lock()
			results = append(results, r)
			mu.Unlock()
		}(ch)
	}
	wg.Wait()
	return results
}

// AlertToNotification storage-layer Alert → notification payload; returns nil when the event type cannot be derived.
func AlertToNotification(alert *storage.Alert) *Notification {
	if alert == nil {
		return nil
	}
	n := &Notification{
		Title:   alert.Title,
		Message: alert.Message,
		Level:   alert.Type,
		Time:    time.Now(),
	}
	if alert.ResourceType != nil {
		n.ResourceType = *alert.ResourceType
	}
	if alert.ResourceID != nil {
		n.ResourceID = *alert.ResourceID
	}
	n.EventType = getAlertEventType(alert)
	return n
}

// notificationLabels Herald-compatible event labels (fields matching the existing buildEventLabels)
func notificationLabels(n *Notification) map[string]string {
	labels := map[string]string{
		"level":   n.Level,
		"title":   n.Title,
		"message": n.Message,
	}
	if n.ResourceID != "" {
		labels["resource_id"] = n.ResourceID
	}
	if n.ResourceType != "" {
		labels["resource_type"] = n.ResourceType
	}
	return labels
}

// targetHost extracts the host from a URL as the target summary; on parse failure returns the raw text truncated.
func targetHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		if len(raw) > 40 {
			return raw[:40]
		}
		return raw
	}
	return u.Host
}
