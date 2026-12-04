package alert

import (
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/notification"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Alert threshold Setting keys (see docs/guide/probe-enhance-design.md M2 / D12)
const (
	DiskThresholdSettingKey   = "alert.disk_percent"
	MemoryThresholdSettingKey = "alert.memory_percent"
	CertWarnDaysSettingKey    = "alert.cert_warn_days"
	CertInfoDaysSettingKey    = "alert.cert_info_days"
)

// Threshold bounds and defaults (the API layer validates with the same rules)
const (
	MinPercentThreshold    = 50
	MaxPercentThreshold    = 99
	DefaultDiskThreshold   = 80
	DefaultMemoryThreshold = 85

	MinCertWarnDays     = 1
	MaxCertWarnDays     = 90
	DefaultCertWarnDays = 7

	MinCertInfoDays     = 1
	MaxCertInfoDays     = 365
	DefaultCertInfoDays = 30
)

// Generator warning generator
type Generator struct {
	db              *storage.DB
	notifier        *notification.Service
	notificationCfg *config.NotificationConfig
	// Thresholds (configurable in M2): CheckAllChecks refreshes them from the
	// Setting table each round; unit tests calling a single Check directly get the initial defaults
	diskThreshold int
	memThreshold  int
	certWarnDays  int
	certInfoDays  int
}

// NewGenerator creates a warning generator
func NewGenerator(db *storage.DB, notifier *notification.Service, notifCfg *config.NotificationConfig) *Generator {
	return &Generator{
		db:              db,
		notifier:        notifier,
		notificationCfg: notifCfg,
		diskThreshold:   DefaultDiskThreshold,
		memThreshold:    DefaultMemoryThreshold,
		certWarnDays:    DefaultCertWarnDays,
		certInfoDays:    DefaultCertInfoDays,
	}
}

// CheckAllChecks checks all warning conditions
func (g *Generator) CheckAllChecks() {
	g.loadThresholds()
	g.CheckExpiringCertificates()
	g.CheckDownServices()
	g.CheckOfflineAgents()
	g.CheckExpiredDomains()
	g.CheckDiskSpace(g.diskThreshold)
	g.CheckMemoryUsage(g.memThreshold)
}

// loadThresholds reads the alert thresholds from the Setting table (M2/D13:
// hourly polling reads once per round, no caching needed); keeps the current values when unset or out of range
func (g *Generator) loadThresholds() {
	applyInt := func(key string, minV, maxV int, dst *int) {
		v, err := g.db.GetSetting(key)
		if err != nil || v == "" {
			return
		}
		if n, convErr := strconv.Atoi(v); convErr == nil && n >= minV && n <= maxV {
			*dst = n
		}
	}
	applyInt(DiskThresholdSettingKey, MinPercentThreshold, MaxPercentThreshold, &g.diskThreshold)
	applyInt(MemoryThresholdSettingKey, MinPercentThreshold, MaxPercentThreshold, &g.memThreshold)
	applyInt(CertWarnDaysSettingKey, MinCertWarnDays, MaxCertWarnDays, &g.certWarnDays)
	applyInt(CertInfoDaysSettingKey, MinCertInfoDays, MaxCertInfoDays, &g.certInfoDays)
}

// CheckExpiringCertificates checks for certificates about to expire
func (g *Generator) CheckExpiringCertificates() {
	certificates, err := g.db.ListCertificates()
	if err != nil {
		log.Printf("Failed to list certificates: %v", err)
		return
	}

	now := time.Now()
	for _, cert := range certificates {
		if cert.Status != "valid" {
			continue
		}

		daysUntilExpiry := int(cert.ExpiresAt.Sub(now).Hours() / 24)

		var alertType string
		var title string
		var shouldAlert bool

		switch {
		case daysUntilExpiry <= 0:
			alertType = "error"
			title = "证书已过期"
			shouldAlert = true
		case daysUntilExpiry <= g.certWarnDays:
			alertType = "error"
			title = fmt.Sprintf("证书即将过期（%d天内）", g.certWarnDays)
			shouldAlert = true
		case daysUntilExpiry <= g.certInfoDays:
			alertType = "warning"
			title = fmt.Sprintf("证书即将过期（%d天内）", g.certInfoDays)
			shouldAlert = true
		}

		if shouldAlert {
			message := fmt.Sprintf("域名 %s 的证书将在 %d 天后过期", cert.DomainName, daysUntilExpiry)
			g.createAlertIfNotExists(alertType, title, message, cert.ID, "certificate")
		}
	}
}

// CheckDownServices checks for down services
func (g *Generator) CheckDownServices() {
	services, err := g.db.ListServices()
	if err != nil {
		log.Printf("Failed to list services: %v", err)
		return
	}

	for _, service := range services {
		if service.Status == "down" {
			title := "服务宕机"
			message := fmt.Sprintf("服务 %s (%s) 处于宕机状态", service.Name, service.Type)
			g.createAlertIfNotExists("error", title, message, service.ID, "service")
		}
	}
}

// CheckOfflineAgents checks for offline Agents
func (g *Generator) CheckOfflineAgents() {
	agents, err := g.db.ListAgents()
	if err != nil {
		log.Printf("Failed to list agents: %v", err)
		return
	}

	for _, agent := range agents {
		if agent.Status == "offline" {
			title := "Agent 离线"
			message := fmt.Sprintf("Agent %s (%s) 已离线", agent.Hostname, agent.IP)
			g.createAlertIfNotExists("warning", title, message, agent.ID, "agent")
		}
	}
}

// CheckExpiredDomains checks for expired domains
func (g *Generator) CheckExpiredDomains() {
	domains, err := g.db.ListDomains()
	if err != nil {
		log.Printf("Failed to list domains: %v", err)
		return
	}

	for _, domain := range domains {
		if domain.Status == "expired" {
			title := "域名已过期"
			message := fmt.Sprintf("域名 %s 已过期", domain.Domain)
			g.createAlertIfNotExists("error", title, message, domain.ID, "domain")
		}
	}
}

// CheckDiskSpace checks disk space
func (g *Generator) CheckDiskSpace(thresholdPercent int) {
	if g == nil || g.db == nil {
		return
	}
	// Fetch the latest system info snapshots
	snapshots, err := g.db.ListSystemInfoSnapshots()
	if err != nil {
		log.Printf("Failed to get system snapshots: %v", err)
		return
	}

	for _, snapshot := range snapshots {
		// Check disk usage
		if snapshot.DiskUsagePercent >= float64(thresholdPercent) {
			title := "磁盘空间不足"
			message := fmt.Sprintf("Agent %s (%s) 磁盘使用率已达 %.1f%%，超过阈值 %d%%",
				snapshot.Hostname, snapshot.AgentID, snapshot.DiskUsagePercent, thresholdPercent)
			g.createAlertIfNotExists("warning", title, message, snapshot.AgentID, "agent")
		}
	}
}

// CheckMemoryUsage checks memory usage
func (g *Generator) CheckMemoryUsage(thresholdPercent int) {
	if g == nil || g.db == nil {
		return
	}
	// Fetch the latest system info snapshots
	snapshots, err := g.db.ListSystemInfoSnapshots()
	if err != nil {
		log.Printf("Failed to get system snapshots: %v", err)
		return
	}

	for _, snapshot := range snapshots {
		// Check memory usage
		if snapshot.MemUsagePercent >= float64(thresholdPercent) {
			title := "内存使用率过高"
			message := fmt.Sprintf("Agent %s (%s) 内存使用率已达 %.1f%%，超过阈值 %d%%",
				snapshot.Hostname, snapshot.AgentID, snapshot.MemUsagePercent, thresholdPercent)
			g.createAlertIfNotExists("warning", title, message, snapshot.AgentID, "agent")
		}
	}
}

// createAlertIfNotExists creates an alert only when no unread alert with the same resource and title exists (M2/D15 real dedup).
// While polling, a still-present problem yields one alert and one notification;
// after the user marks it read, the same problem reappearing is recreated and notified again. A failed dedup lookup
// is treated as no duplicate, better too many than too few — a reminder beats a miss.
func (g *Generator) createAlertIfNotExists(alertType, title, message, resourceID, resourceType string) {
	exists, err := g.db.HasUnreadAlert(resourceType, resourceID, title)
	if err != nil {
		log.Printf("Failed to check existing alerts: %v", err)
	} else if exists {
		return
	}

	alert := &storage.Alert{
		Type:         alertType,
		Title:        title,
		Message:      message,
		ResourceID:   &resourceID,
		ResourceType: &resourceType,
		Read:         false,
	}

	if err := g.db.CreateAlert(alert); err != nil {
		log.Printf("Failed to create alert: %v", err)
		return
	}

	// Send the external notification (non-blocking, multi-channel fanout; the event allowlist is filtered inside Service).
	// Notify only when a genuinely new alert is created; rounds that hit the dedup stay quiet.
	g.notifier.SendAlertNonBlocking(alert)
}

// CleanupOldAlerts cleans up old warnings
func (g *Generator) CleanupOldAlerts(olderThan time.Duration) {
	if err := g.db.DeleteOldAlerts(olderThan); err != nil {
		log.Printf("Failed to cleanup old alerts: %v", err)
	}
}

// DriftAlertMaxItems is the most objects listed in drift alert details (extra ones are truncated with a hint)
const DriftAlertMaxItems = 10

// CheckDriftScan turns drift scan results into alerts (M2/D16): when
// driftedNames is non-empty it emits one summary alert per agent, with a fixed
// title → only reported once per host while unread (real dedup); an empty list
// (all consistent) does nothing, no auto resolve — the user marks it read after handling, and a further drift recreates and notifies again.
func (g *Generator) CheckDriftScan(agentID, hostname string, driftedNames []string) {
	if len(driftedNames) == 0 {
		return
	}
	title := "配置漂移：主机 " + hostname
	detail := driftedNames
	suffix := ""
	if len(detail) > DriftAlertMaxItems {
		detail = detail[:DriftAlertMaxItems]
		suffix = fmt.Sprintf("（等共 %d 项）", len(driftedNames))
	}
	message := "以下对象与面板最后一次保存的内容不一致：\n" +
		strings.Join(detail, "\n")
	if suffix != "" {
		message += "\n" + suffix
	}
	g.createAlertIfNotExists("warning", title, message, agentID, "agent")
}

// DiskAlertMaxItems is the most disks listed in disk alert details (extra ones are truncated with a hint)
const DiskAlertMaxItems = 10

// CheckDiskHealth turns disk health scan results into alerts (see disk-health-design.md D9):
// one summary alert per agent, with two title variants by level → real dedup within the same level while unread,
// while a warning (sector anomaly) upgrading to error (disk FAILED) can stack because the title differs —
// a reasonable new event. unknown disks (permission/unsupported) are filtered by the caller and not alerted.
func (g *Generator) CheckDiskHealth(agentID, hostname string, hasFailed bool, issues []string) {
	if len(issues) == 0 {
		return
	}
	title := "磁盘健康提醒：主机 " + hostname
	level := "warning"
	if hasFailed {
		title = "磁盘健康告警：主机 " + hostname
		level = "error"
	}
	detail := issues
	suffix := ""
	if len(detail) > DiskAlertMaxItems {
		detail = detail[:DiskAlertMaxItems]
		suffix = fmt.Sprintf("（等共 %d 块）", len(issues))
	}
	message := "以下磁盘健康指标异常，建议尽快备份数据：\n" +
		strings.Join(detail, "\n")
	if suffix != "" {
		message += "\n" + suffix
	}
	g.createAlertIfNotExists(level, title, message, agentID, "agent")
}

// CheckDDNS raises DDNS scan failure alerts (see ddns-design.md D8): title
// dedups by record name — the same failure is reminded only once until it is handled; recovery is not alerted (silent self-heal).
func (g *Generator) CheckDDNS(recordName, reason string) {
	title := "DDNS 失败：" + recordName
	message := "动态域名解析检查失败，域名可能已指向过期 IP：\n" + reason
	g.createAlertIfNotExists("warning", title, message, recordName, "ddns")
}

// CheckNasPool raises NAS storage pool anomaly alerts (see nas-design.md D5):
// title dedups by pool name — the same anomaly is reminded only once per pool name until it is handled;
// failed upgrades to error level (title upgrades in sync, warning→error stacking is a reasonable new event); nothing more after recovery.
func (g *Generator) CheckNasPool(agentID, hostname, poolName, state, detail string) {
	title := "存储池异常：" + poolName + "（主机 " + hostname + "）"
	level := "warning"
	message := "存储池状态为 " + state + "，存在降级或同步风险，建议检查成员盘：\n" + detail
	if state == "failed" {
		title = "存储池故障：" + poolName + "（主机 " + hostname + "）"
		level = "error"
		message = "存储池已不可用，数据访问可能中断，建议立即检查 RAID 成员盘并备份：\n" + detail
	}
	g.createAlertIfNotExists(level, title, message, poolName, "nas_pool")
}

// CheckNasUsage raises NAS mount capacity over-threshold alerts (see nas-design.md D5): title
// dedups by mount path; nothing more after recovery. title stays stable and carries no usage
// figure (same pattern as CheckDiskSpace) — otherwise a slowly growing disk would emit a new alert every 1%.
func (g *Generator) CheckNasUsage(agentID, hostname, mountPath string, usedPercent int) {
	title := "存储空间告警：" + mountPath + "（主机 " + hostname + "）"
	message := fmt.Sprintf("挂载点 %s 容量使用率 %d%%，超过告警阈值，请清理或扩容。", mountPath, usedPercent)
	g.createAlertIfNotExists("warning", title, message, mountPath, "nas_mount")
}

// CheckACME raises certificate issuance/renewal failure alerts (real dedup: reported once per primary domain while unread)
func (g *Generator) CheckACME(primaryDomain, reason string) {
	title := "证书签发失败：" + primaryDomain
	message := "ACME 自动签发/续期失败，证书可能临期无法续：\n" + reason
	g.createAlertIfNotExists("warning", title, message, primaryDomain, "acme")
}

// ServiceHealthIssue is one service-health probe alert material (service-health D9)
type ServiceHealthIssue struct {
	ProbeID   string
	Title     string // must contain probeId (the dedup key for real dedup of the same probe while unread)
	Message   string
	AlertType string // error / warning
}

// CheckServiceHealth turns service health probe results into alerts (see service-health-design.md
// D9): each issue carries its own title (containing probeId) → the same probe is reported once while unread;
// recovery does not auto resolve (same stance as drift/disk: the user marks it read after handling, and a later sink recreates it).
func (g *Generator) CheckServiceHealth(agentID string, issues []ServiceHealthIssue) {
	for _, iss := range issues {
		g.createAlertIfNotExists(iss.AlertType, iss.Title, iss.Message, agentID, "agent")
	}
}
