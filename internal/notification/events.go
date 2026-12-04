package notification

import (
	"strings"

	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Event is the Herald event structure
type Event struct {
	Type   string            `json:"type"`
	Labels map[string]string `json:"labels"`
}

// EventType constants for event types
const (
	CertificateExpired  = "certificate.expired"
	CertificateExpiring = "certificate.expiring"
	CertificateWarning  = "certificate.warning"
	ServiceDown         = "service.down"
	ServiceUp           = "service.up" // Recovery notice (probe edge detection; must be explicitly enabled in the events whitelist)
	AgentOffline        = "agent.offline"
	DomainExpired       = "domain.expired"
	BackupFailed        = "backup.failed"        // Backup job failed (backup scheduling loop; must be explicitly enabled in the events whitelist)
	BackupRemoteFailed  = "backup.remote-failed" // Local copy succeeded but the rclone push failed (M2 D21, explicitly enabled in the whitelist)

	ServerBackupRemoteFailed = "server_backup.remote-failed" // Local panel-database backup succeeded but the rclone push failed (server-backup M2 D16, explicitly enabled in the whitelist)

	RecordingRemoteFailed = "recording.remote-failed" // Recording archive push failed (the local copy still exists and can be re-pushed within the retention window; recording M2 D17, explicitly enabled in the whitelist)

	// Service health probes and self-healing (service-health-design.md D9, explicitly enabled in the whitelist)
	ServiceHealthDown        = "service_health.down"         // Probe failed consecutively up to the threshold
	ServiceHealthUp          = "service_health.up"           // Probe recovered
	ServiceHealthHealed      = "service_health.healed"       // Self-heal restart succeeded
	ServiceHealthHealFailed  = "service_health.heal_failed"  // Self-heal restart attempt failed
	ServiceHealthHealBlocked = "service_health.heal_blocked" // Off-whitelist interception; alerts only, no remediation
	ServiceHealthBackoff     = "service_health.backoff"      // Backoff window budget exhausted; self-healing paused

)

// getAlertEventType resolves the event type corresponding to an Alert
func getAlertEventType(alert *storage.Alert) string {
	if alert.ResourceType == nil {
		return ""
	}

	rt := strings.ToLower(*alert.ResourceType)

	switch rt {
	case "certificate":
		if strings.Contains(alert.Title, "已过期") {
			return CertificateExpired
		}
		if strings.Contains(alert.Title, "7天") {
			return CertificateExpiring
		}
		if strings.Contains(alert.Title, "30天") {
			return CertificateWarning
		}
	case "service":
		if alert.Type == "error" && strings.Contains(alert.Title, "宕机") {
			return ServiceDown
		}
	case "agent":
		if alert.Type == "warning" && strings.Contains(alert.Title, "离线") {
			return AgentOffline
		}
	case "domain":
		if alert.Type == "error" && strings.Contains(alert.Title, "过期") {
			return DomainExpired
		}
	}

	return ""
}

// AlertToEvent converts an Alert into a Herald Event
func AlertToEvent(alert *storage.Alert, cfg *config.NotificationConfig) *Event {
	if cfg == nil || !cfg.Enabled {
		return nil
	}

	eventType := getAlertEventType(alert)
	if eventType == "" {
		return nil
	}

	// Check whether the event is enabled. The map key in the config is a business name; the real event type is in eventCfg.Type.
	enabled := false
	for _, eventCfg := range cfg.Events {
		if eventCfg != nil && eventCfg.Type == eventType && eventCfg.Enabled {
			enabled = true
			break
		}
	}
	if !enabled {
		return nil
	}

	return &Event{
		Type:   eventType,
		Labels: buildEventLabels(alert),
	}
}

// buildEventLabels builds event labels from an Alert
func buildEventLabels(alert *storage.Alert) map[string]string {
	labels := make(map[string]string)

	labels["level"] = alert.Type
	labels["title"] = alert.Title
	labels["message"] = alert.Message

	if alert.ResourceID != nil {
		labels["resource_id"] = *alert.ResourceID
	}
	if alert.ResourceType != nil {
		labels["resource_type"] = *alert.ResourceType
	}

	return labels
}
