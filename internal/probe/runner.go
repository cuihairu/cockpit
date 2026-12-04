package probe

import (
	"context"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cuihairu/cockpit/internal/cert"
	"github.com/cuihairu/cockpit/internal/health"
	"github.com/cuihairu/cockpit/internal/notification"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Probe interval bounds (seconds): lower bound prevents self-DDoS, upper bound no better than disabling probing
const (
	MinIntervalSeconds = 30
	MaxIntervalSeconds = 3600
	DefaultInterval    = 5 * time.Minute
)

// Fail-threshold bounds: how many consecutive failures mark a resource down (filters transient jitter)
const (
	MinFailThreshold     = 1
	MaxFailThreshold     = 10
	DefaultFailThreshold = 2
)

// IntervalSettingKey the probe interval key in the storage.Setting table
const IntervalSettingKey = "probe.interval_seconds"

// FailThresholdSettingKey the consecutive-fail threshold key in the storage.Setting table
const FailThresholdSettingKey = "probe.fail_threshold"

// probeHistoryRetention probe history retention; probeHistoryPruneInterval prune frequency
const (
	probeHistoryRetention     = 30 * 24 * time.Hour
	probeHistoryPruneInterval = 24 * time.Hour
)

// ProbeResult result of a single probe
type ProbeResult struct {
	ResourceType string    `json:"resource_type"` // domain / service / certificate
	ResourceID   string    `json:"resource_id"`
	Name         string    `json:"name"`
	Status       string    `json:"status"` // healthy / unhealthy / degraded
	LatencyMs    int64     `json:"latency_ms"`
	Message      string    `json:"message"`
	CheckedAt    time.Time `json:"checked_at"`
	Error        string    `json:"error,omitempty"`
}

// ProbeResults result set of one probe round
type ProbeResults struct {
	Results      []ProbeResult `json:"results"`
	Domains      int           `json:"domains"`
	Services     int           `json:"services"`
	Certificates int           `json:"certificates"`
	Healthy      int           `json:"healthy"`
	Unhealthy    int           `json:"unhealthy"`
	Duration     time.Duration `json:"duration"`
}

// serviceState per-service consecutive-fail count and notified flag (for probe edge notifications)
type serviceState struct {
	failCount int
	notified  bool
}

// healthChecker abstracts the health-checking capability Runner depends on; *health.Checker
// satisfies it, and tests can inject a fake to cover hard-to-realize combinations like DNS+HTTP double health.
type healthChecker interface {
	CheckHTTP(service, target string, expectedStatus int) *health.Result
	CheckDNS(service, target string) *health.Result
	CheckTCP(service, addr string) *health.Result
}

// Runner automatic health probe runner
type Runner struct {
	db            *storage.DB
	healthChecker healthChecker
	certMonitor   *cert.Monitor
	// intervalSeconds probe interval (seconds). atomic read/write: API threads call SetInterval,
	// the probe loop's time.After(Interval()) re-reads each round; interval changes take effect next round.
	intervalSeconds atomic.Int64
	// failThreshold consecutive-fail count to mark down, same atomic pattern as interval
	failThreshold atomic.Int64
	notifier      *notification.Service
	// serviceStates service edge state; only accessed inside the probe loop goroutine, no locking needed
	serviceStates map[string]*serviceState
	// lastPrune last history-prune time; only accessed inside the probe loop goroutine
	lastPrune time.Time
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

// NewRunner creates a probe runner
func NewRunner(db *storage.DB, interval time.Duration, notifier *notification.Service) *Runner {
	if interval <= 0 {
		interval = DefaultInterval
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Runner{
		db:            db,
		healthChecker: health.NewChecker(health.Config{Timeout: 10 * time.Second}),
		certMonitor:   cert.NewMonitor(cert.Config{Timeout: 10 * time.Second}),
		notifier:      notifier,
		serviceStates: make(map[string]*serviceState),
		ctx:           ctx,
		cancel:        cancel,
	}
	r.intervalSeconds.Store(int64(interval / time.Second))
	r.failThreshold.Store(DefaultFailThreshold)
	return r
}

// Interval current probe interval
func (r *Runner) Interval() time.Duration {
	secs := r.intervalSeconds.Load()
	if secs <= 0 {
		secs = int64(DefaultInterval / time.Second)
	}
	return time.Duration(secs) * time.Second
}

// SetInterval dynamically adjust the probe interval (effective next round); non-positive values ignored.
// Values outside [Min, Max] bounds are clamped; the caller (API layer) already validated.
func (r *Runner) SetInterval(d time.Duration) {
	secs := int64(d / time.Second)
	if secs <= 0 {
		return
	}
	if secs < MinIntervalSeconds {
		secs = MinIntervalSeconds
	}
	if secs > MaxIntervalSeconds {
		secs = MaxIntervalSeconds
	}
	r.intervalSeconds.Store(secs)
}

// FailThreshold current consecutive-fail threshold
func (r *Runner) FailThreshold() int {
	n := r.failThreshold.Load()
	if n < MinFailThreshold || n > MaxFailThreshold {
		return DefaultFailThreshold
	}
	return int(n)
}

// SetFailThreshold dynamically adjust the failure threshold (effective next round);
// Values outside [Min, Max] bounds are clamped; the caller (API layer) already validated.
func (r *Runner) SetFailThreshold(n int) {
	if n < MinFailThreshold {
		n = MinFailThreshold
	}
	if n > MaxFailThreshold {
		n = MaxFailThreshold
	}
	r.failThreshold.Store(int64(n))
}

// LoadFailThreshold read the persisted failure threshold from the Setting table (called once at startup).
// Unlike SetFailThreshold's clamping: a stored value is applied only when within the valid range,
// out-of-range/invalid values are ignored and the current value is kept.
func (r *Runner) LoadFailThreshold() {
	if r.db == nil {
		return
	}
	v, err := r.db.GetSetting(FailThresholdSettingKey)
	if err != nil || v == "" {
		return
	}
	if n, convErr := strconv.Atoi(v); convErr == nil && n >= MinFailThreshold && n <= MaxFailThreshold {
		r.failThreshold.Store(int64(n))
	}
}

// Start the periodic probe loop
func (r *Runner) Start() {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		// run the first round 10 seconds after start
		select {
		case <-time.After(10 * time.Second):
		case <-r.ctx.Done():
			return
		}
		r.RunAllChecks()

		for {
			// re-read the interval each round: SetInterval naturally applies next round (Ticker can't do this)
			select {
			case <-time.After(r.Interval()):
				r.RunAllChecks()
			case <-r.ctx.Done():
				return
			}
		}
	}()
}

// Stop the probe loop
func (r *Runner) Stop() {
	r.cancel()
	r.wg.Wait()
}

// RunAllChecks run one full probe round
func (r *Runner) RunAllChecks() *ProbeResults {
	start := time.Now()
	results := &ProbeResults{}

	var domainResults []ProbeResult
	var serviceResults []ProbeResult
	var certResults []ProbeResult

	// probe the three resource types in parallel
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		domainResults = r.checkDomains()
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		serviceResults = r.checkServices()
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		certResults = r.checkCertificates()
	}()

	wg.Wait()

	// aggregate results
	results.Results = append(results.Results, domainResults...)
	results.Results = append(results.Results, serviceResults...)
	results.Results = append(results.Results, certResults...)
	results.Domains = len(domainResults)
	results.Services = len(serviceResults)
	results.Certificates = len(certResults)

	for _, res := range results.Results {
		if res.Status == "healthy" || res.Status == "active" || res.Status == "valid" {
			results.Healthy++
		} else if res.Error != "" || res.Status == "unhealthy" || res.Status == "down" || res.Status == "error" {
			results.Unhealthy++
		}
	}

	results.Duration = time.Since(start)

	// persist history + prune records past retention on demand (failures only log, never block the main probe flow)
	r.recordHistory(results.Results)
	r.maybePruneHistory()

	// if any resource was probed, print a summary log
	total := results.Domains + results.Services + results.Certificates
	if total > 0 {
		log.Printf("[probe] Completed: %d resources checked (%d domains, %d services, %d certs) in %v — %d healthy, %d unhealthy",
			total, results.Domains, results.Services, results.Certificates, results.Duration, results.Healthy, results.Unhealthy)
	} else {
		log.Printf("[probe] No resources to probe")
	}

	return results
}

// recordHistory batch-write one round's probe results into the history table (D8/D9: all three target types recorded, failures don't block)
func (r *Runner) recordHistory(results []ProbeResult) {
	if r.db == nil || len(results) == 0 {
		return
	}
	rows := make([]*storage.ProbeResult, 0, len(results))
	for _, res := range results {
		rows = append(rows, &storage.ProbeResult{
			ResourceType: res.ResourceType,
			ResourceID:   res.ResourceID,
			Name:         res.Name,
			Status:       res.Status,
			LatencyMs:    int(res.LatencyMs),
			Message:      res.Message,
			CheckedAt:    res.CheckedAt,
		})
	}
	if err := r.db.CreateProbeResults(rows); err != nil {
		log.Printf("[probe] Failed to record history: %v", err)
	}
}

// maybePruneHistory prune history past retention once when >24h since last prune (D10);
// only called inside the probe loop; lastPrune needs no locking
func (r *Runner) maybePruneHistory() {
	if r.db == nil || time.Since(r.lastPrune) < probeHistoryPruneInterval {
		return
	}
	r.lastPrune = time.Now()
	cutoff := time.Now().Add(-probeHistoryRetention)
	if n, err := r.db.DeleteProbeResultsOlderThan(cutoff); err != nil {
		log.Printf("[probe] History prune failed: %v", err)
	} else if n > 0 {
		log.Printf("[probe] Pruned %d probe history rows older than %s", n, cutoff.Format("2006-01-02"))
	}
	// prune the probe agent fault windows on the same cadence (service detection agent B5)
	if n, err := r.db.DeleteProbeWindowsOlderThan(cutoff); err != nil {
		log.Printf("[probe] Window prune failed: %v", err)
	} else if n > 0 {
		log.Printf("[probe] Pruned %d probe windows older than %s", n, cutoff.Format("2006-01-02"))
	}
}

// checkDomains probe all domains
func (r *Runner) checkDomains() []ProbeResult {
	domains, err := r.db.ListDomains()
	if err != nil || len(domains) == 0 {
		return nil
	}

	var results []ProbeResult
	for _, d := range domains {
		result := r.probeDomain(d)
		results = append(results, result)

		// update the domain status in the database
		status := "active"
		if result.Error != "" {
			status = "down"
		}
		if err := r.db.UpdateDomainStatus(d.ID, status); err != nil {
			log.Printf("[probe] Failed to update domain %s: %v", d.Domain, err)
		}
	}
	return results
}

// probeDomain probe a single domain
func (r *Runner) probeDomain(d *storage.Domain) ProbeResult {
	// DNS resolution check
	dnsResult := r.healthChecker.CheckDNS(d.Domain, d.Domain)

	// HTTP HEAD check (only when the domain may resolve)
	var httpStatus health.Status
	if dnsResult.Status == health.StatusHealthy {
		httpResult := r.healthChecker.CheckHTTP(d.Domain, "https://"+d.Domain, 0)
		httpStatus = httpResult.Status

		// if HTTPS is unreachable, fall back to HTTP
		if httpResult.Status == health.StatusUnhealthy {
			httpResult = r.healthChecker.CheckHTTP(d.Domain, "http://"+d.Domain, 0)
			httpStatus = httpResult.Status
		}
	}

	now := time.Now()
	pr := ProbeResult{
		ResourceType: "domain",
		ResourceID:   d.ID,
		Name:         d.Domain,
		CheckedAt:    now,
	}

	if dnsResult.Status != health.StatusHealthy {
		pr.Status = "down"
		pr.Message = dnsResult.Message
		pr.Error = dnsResult.Message
		return pr
	}

	if httpStatus != health.StatusHealthy {
		pr.Status = "degraded"
		pr.Message = "DNS resolves but HTTP failed"
		return pr
	}

	pr.Status = "active"
	pr.Message = "DNS resolves, HTTP reachable"
	pr.LatencyMs = dnsResult.Latency.Milliseconds()
	return pr
}

// checkServices probe all services
func (r *Runner) checkServices() []ProbeResult {
	services, err := r.db.ListServices()
	if err != nil || len(services) == 0 {
		return nil
	}

	var results []ProbeResult
	for _, s := range services {
		result := r.probeService(s)
		results = append(results, result)

		// update service status
		if err := r.db.UpdateServiceStatus(s.ID, result.Status, int(result.LatencyMs), time.Now()); err != nil {
			log.Printf("[probe] Failed to update service %s: %v", s.Name, err)
		}

		// edge notifications: send down when consecutive failures hit the threshold, up on recovery (runs only inside the probe loop goroutine)
		r.trackServiceEdge(result)
	}
	return results
}

// trackServiceEdge service-state edge detection and immediate notification.
// only FailThreshold() consecutive failures mark it down (filters transient jitter),
// no repeat after the notification fires; on recovery (probe success) send a service.up recovery notice.
// whether an event is actually delivered is filtered by notification.Service via the cfg.Events allowlist.
func (r *Runner) trackServiceEdge(res ProbeResult) {
	key := res.ResourceType + "/" + res.ResourceID
	st := r.serviceStates[key]
	if st == nil {
		st = &serviceState{}
		r.serviceStates[key] = st
	}

	if res.Error != "" || res.Status == "down" {
		st.failCount++
		// >= rather than ==: still triggers after the threshold is lowered at runtime
		if st.failCount >= r.FailThreshold() && !st.notified {
			st.notified = true
			r.notifyService(res, notification.ServiceDown,
				fmt.Sprintf("服务 %s 连续 %d 次探测失败：%s", res.Name, st.failCount, res.Message))
		}
		return
	}

	// probe success: reset the fail count; if down was already notified, send a recovery notice
	if st.notified {
		st.notified = false
		st.failCount = 0
		r.notifyService(res, notification.ServiceUp,
			fmt.Sprintf("服务 %s 已恢复（延迟 %dms）", res.Name, res.LatencyMs))
		return
	}
	st.failCount = 0
}

// notifyService send service status-change notifications asynchronously via the notification service
func (r *Runner) notifyService(res ProbeResult, eventType, message string) {
	if r.notifier == nil {
		return
	}
	level := "info"
	if eventType == notification.ServiceDown {
		level = "error"
	}
	r.notifier.SendNonBlocking(&notification.Notification{
		EventType:    eventType,
		Title:        res.Name,
		Message:      message,
		Level:        level,
		ResourceType: res.ResourceType,
		ResourceID:   res.ResourceID,
		Time:         time.Now(),
	})
}

// resolveBindingTarget resolve a binding://{agentID}/{target} reference (D7):
// look up domain_bindings by agent+target; on an enabled binding return
// https://{current domain}. target may be docker:// form (slashes inside); the referencing side splits on
// the first slash to split off agentID, then matches the whole string. The reference key is stable — when binding
// (delete-old, create-new with same agent+target), probing follows automatically.
func (r *Runner) resolveBindingTarget(target string) (string, error) {
	ref := strings.TrimPrefix(target, "binding://")
	agentID, bt, ok := strings.Cut(ref, "/")
	if !ok || agentID == "" || bt == "" {
		return "", fmt.Errorf("invalid binding reference %q (want binding://agentID/target)", target)
	}
	b, err := r.db.GetDomainBindingByAgentTarget(agentID, bt)
	if err != nil {
		return "", fmt.Errorf("binding reference %q not found", target)
	}
	if !b.Enabled {
		return "", fmt.Errorf("binding reference %q is disabled", target)
	}
	return "https://" + b.Domain, nil
}

// probeService probe a single service
func (r *Runner) probeService(s *storage.Service) ProbeResult {
	pr := ProbeResult{
		ResourceType: "service",
		ResourceID:   s.ID,
		Name:         s.Name,
		CheckedAt:    time.Now(),
	}

	target := s.URL
	if target == "" {
		target = s.Name
	}

	// D7 domain reference: binding://{agentID}/{target} resolves to https://{current domain} —
	// the reference key is stable, probing follows after binding changes domain (no manual copy). http/https only;
	// a broken reference records a down error (visible, not silent)
	if strings.HasPrefix(target, "binding://") {
		if s.Type != "http" && s.Type != "https" {
			pr.Status = "down"
			pr.Error = "binding reference requires http/https type"
			pr.Message = pr.Error
			return pr
		}
		resolved, err := r.resolveBindingTarget(target)
		if err != nil {
			pr.Status = "down"
			pr.Error = err.Error()
			pr.Message = err.Error()
			return pr
		}
		target = resolved
	}

	switch s.Type {
	case "http", "https":
		result := r.healthChecker.CheckHTTP(s.Name, target, 0)
		pr.LatencyMs = result.Latency.Milliseconds()
		if result.Status == health.StatusHealthy {
			pr.Status = "up"
			pr.Message = "HTTP " + result.Message
		} else {
			pr.Status = "down"
			pr.Error = result.Message
			pr.Message = result.Message
		}
	default:
		// TCP port check: parse host:port from the URL or name
		host, port := parseHostPort(target)
		if host == "" {
			host = target
			port = "80"
		}
		addr := net.JoinHostPort(host, port)
		result := r.healthChecker.CheckTCP(s.Name, addr)
		pr.LatencyMs = result.Latency.Milliseconds()
		if result.Status == health.StatusHealthy {
			pr.Status = "up"
			pr.Message = "TCP connected"
		} else {
			pr.Status = "down"
			pr.Error = result.Message
			pr.Message = result.Message
		}
	}

	return pr
}

// checkCertificates probe all certificates
func (r *Runner) checkCertificates() []ProbeResult {
	certs, err := r.db.ListCertificates()
	if err != nil || len(certs) == 0 {
		return nil
	}

	var results []ProbeResult
	for _, c := range certs {
		result := r.probeCertificate(c)
		results = append(results, result)

		// update certificate status
		if err := r.db.UpdateCertificateStatus(c.ID, result.Status, c.ExpiresAt); err != nil {
			log.Printf("[probe] Failed to update certificate %s: %v", c.ID, err)
		}
	}
	return results
}

// probeCertPort the certificate probe port. Package-level var exists only for test injection; the default is the production value.
var probeCertPort = 443

// probeCertificate probe a single certificate
func (r *Runner) probeCertificate(c *storage.Certificate) ProbeResult {
	pr := ProbeResult{
		ResourceType: "certificate",
		ResourceID:   c.ID,
		Name:         c.DomainName,
		CheckedAt:    time.Now(),
	}

	info, err := r.certMonitor.CheckDomain(c.DomainName, probeCertPort)
	if err != nil {
		pr.Status = "error"
		pr.Error = err.Error()
		pr.Message = "TLS handshake failed"
		return pr
	}

	pr.LatencyMs = int64(time.Until(info.NotAfter).Abs().Seconds())

	if info.IsExpired {
		pr.Status = "expired"
		pr.Message = "Certificate expired"
	} else if info.DaysLeft < 30 {
		pr.Status = "expiring"
		pr.Message = "Expires in " + strconv.Itoa(info.DaysLeft) + " days"
	} else {
		pr.Status = "valid"
		pr.Message = "Expires in " + strconv.Itoa(info.DaysLeft) + " days"
	}

	// if the cert monitor returned an actual expiry time, also update it into storage
	if !info.NotAfter.IsZero() {
		c.ExpiresAt = info.NotAfter
	}

	return pr
}

// parseHostPort parse host and port from a URL or host:port
func parseHostPort(target string) (host, port string) {
	// strip the protocol prefix
	target = strings.TrimPrefix(target, "http://")
	target = strings.TrimPrefix(target, "https://")
	target = strings.TrimPrefix(target, "tcp://")

	// split off the path
	if idx := strings.Index(target, "/"); idx >= 0 {
		target = target[:idx]
	}

	h, p, err := net.SplitHostPort(target)
	if err == nil {
		return h, p
	}

	// no port specified, default 80. (The branch switching the prefix to 443 is unreachable: after path splitting
	// target has no "//" left, so it always lands here)
	return target, "80"
}
