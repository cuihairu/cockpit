package server

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/cuihairu/cockpit/internal/alert"
	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/storage"
)

// ACME renewal patrol (design in docs/guide/acme-design.md D7/D8):
// patterned after drift/smart/ddns (wake every minute and compare against the interval; Setting is dynamically adjustable,
// 0 = disabled). Each round checks issued certificates with AutoRenew for upcoming expiry
// (ExpiresAt - now < RenewBeforeDays), re-issuing when near expiry; on failure set failed +
// alert (truly deduplicated), and throttle failures by LastRenewAt for 1h to avoid triggering CA rate limits.

const ACMEIntervalSettingKey = "acme.scan_interval_seconds"

const (
	acmeMinIntervalSeconds = 300
	acmeMaxIntervalSeconds = 86400
	acmeDefaultInterval    = 3600
)

// acmeRenewRetryAfter throttles retries after a failed issuance (D8: LE failed-validation limit
// is 5 times/hour/account/hostname; the 1h throttle ensures consecutive patrol failures never hit it)
const acmeRenewRetryAfter = time.Hour

var (
	acmeScanTick      = time.Minute      // wake cadence for comparing the interval
	acmeScanStartWait = 30 * time.Second // wait one round after startup before the first scan
)

var errACMEIntervalRange = fmt.Errorf("scan_interval_seconds out of range [%d, %d]",
	acmeMinIntervalSeconds, acmeMaxIntervalSeconds)

// GetAcmeScanInterval reads the patrol interval; unconfigured/invalid uses the default (0 is valid = disabled)
func (s *Server) GetAcmeScanInterval() int {
	v, err := s.db.GetSetting(ACMEIntervalSettingKey)
	if err != nil || v == "" {
		return acmeDefaultInterval
	}
	n, convErr := strconv.Atoi(v)
	if convErr != nil || (n != 0 && (n < acmeMinIntervalSeconds || n > acmeMaxIntervalSeconds)) {
		return acmeDefaultInterval
	}
	return n
}

// SetAcmeScanInterval validates and writes the patrol interval (0 = disabled, valid)
func (s *Server) SetAcmeScanInterval(seconds int) error {
	if seconds != 0 && (seconds < acmeMinIntervalSeconds || seconds > acmeMaxIntervalSeconds) {
		return errACMEIntervalRange
	}
	return s.db.SetSetting(ACMEIntervalSettingKey, strconv.Itoa(seconds))
}

// acmeScanLoop is the periodic renewal loop (wake every minute and compare the interval; the interval is dynamically adjustable)
func (s *Server) acmeScanLoop() {
	// Startup wait uses locals + a ctx-interruptible select (same as driftScanLoop): shutdown leaves no
	// zombie goroutine in the startup grace period, and leaked loops no longer read package-level cadence variables across test boundaries
	startWait, tick := acmeScanStartWait, acmeScanTick
	select {
	case <-time.After(startWait):
	case <-s.ctx.Done():
		return
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()

	var lastScan time.Time
	for {
		select {
		case <-ticker.C:
			interval := s.GetAcmeScanInterval()
			if interval <= 0 {
				continue // disable patrol
			}
			if !lastScan.IsZero() && time.Since(lastScan) < time.Duration(interval)*time.Second {
				continue
			}
			lastScan = time.Now()
			s.scanACMEOnce()
		case <-s.ctx.Done():
			return
		}
	}
}

// scanACMEOnce runs one round: re-sign issued certificates near expiry; retry failed certificates after throttling
// (otherwise one failed certificate would be stuck forever; the 1h throttle avoids hitting CA failure rate limits, D8).
// pending requires a manual first issuance by the user (creating ≠ immediately issuing is the intended semantics).
func (s *Server) scanACMEOnce() {
	certs, err := s.db.ListAcmeCerts()
	if err != nil || len(certs) == 0 {
		return
	}
	var notifCfg *config.NotificationConfig
	if s.cfg != nil {
		notifCfg = s.cfg.Notification
	}
	generator := alert.NewGenerator(s.db, s.notifier, notifCfg)
	now := time.Now()
	renewed := 0
	for _, cert := range certs {
		if !cert.AutoRenew {
			continue
		}
		switch cert.Status {
		case "issued":
			// Skip if not near expiry (remaining validity ≥ RenewBeforeDays)
			if time.Until(cert.ExpiresAt) >= time.Duration(cert.RenewBeforeDays)*24*time.Hour {
				continue
			}
		case "failed":
			// Failure throttle (D8): skip if the last issuance attempt was less than 1h ago --
			// manual issue is not throttled; explicit user intent takes precedence
			if cert.LastRenewAt > 0 && now.Sub(time.Unix(cert.LastRenewAt, 0)) < acmeRenewRetryAfter {
				continue
			}
		default:
			continue
		}
		if _, err := s.runACMEIssue(cert, generator, now); err == nil {
			renewed++
		}
	}
	if renewed > 0 {
		log.Printf("ACME scan completed: %d certificates renewed", renewed)
	}
}

// runACMEIssue runs the full single-cert issuance/re-issuance flow: call issuer → write back status and output →
// link the observation table (D6) → alert on failure (truly deduplicated). Shared by the issue endpoint and the patrol.
func (s *Server) runACMEIssue(cert *storage.AcmeCert, generator *alert.Generator, now time.Time) (*IssuedResult, error) {
	if s.acme == nil {
		return nil, errors.New("acme issuer not available")
	}
	res, err := s.acme.Issue(cert)
	cert.LastRenewAt = now.Unix()
	cert.CheckedAt = now.Unix()
	if err != nil {
		cert.Status = "failed"
		cert.LastStatus = "failed"
		cert.LastError = err.Error()
		_ = s.db.UpdateAcmeCert(cert)
		if generator != nil {
			generator.CheckACME(cert.PrimaryDomain, err.Error())
		}
		return nil, err
	}
	cert.Status = "issued"
	cert.LastStatus = "ok"
	cert.LastError = ""
	cert.CertificatePEM = res.CertificatePEM
	cert.IssuerPEM = res.IssuerPEM
	cert.PrivateKeyPEM = res.PrivateKeyPEM
	cert.ExpiresAt = res.ExpiresAt
	if err := s.db.UpdateAcmeCert(cert); err != nil {
		return res, err
	}
	s.upsertAcmeCertObservation(cert)
	s.maybeDeployAcmeCert(cert) // push if a deploy target is bound (D14; failure does not roll back issuance status)
	return res, nil
}

// upsertAcmeCertObservation links the certificate observation table after a successful issuance (D6): probe's
// TLS probe continues independent observation of the domain, the two layers complement each other; the observation record uses a deterministic ID
// acme-{config ID} (idempotent), with Labels["source"]="acme" marking the source.
// Failures are only logged (observation linking is not on the critical path of issuance).
func (s *Server) upsertAcmeCertObservation(cert *storage.AcmeCert) {
	id := fmt.Sprintf("acme-%d", cert.ID)
	existing, err := s.db.GetCertificate(id)
	if err != nil {
		if !errors.Is(err, storage.ErrNotFound) {
			log.Printf("ACME observation lookup failed for %s: %v", cert.PrimaryDomain, err)
			return
		}
		existing = &storage.Certificate{
			ID:         id,
			DomainName: cert.PrimaryDomain,
			Labels:     map[string]string{"source": "acme"},
		}
	}
	existing.Issuer = "Let's Encrypt (" + cert.CADirectory + ")"
	existing.Status = "valid"
	existing.ExpiresAt = cert.ExpiresAt
	existing.AutoRenew = cert.AutoRenew
	existing.RenewBeforeDays = cert.RenewBeforeDays
	if existing.Labels == nil {
		existing.Labels = map[string]string{}
	}
	existing.Labels["source"] = "acme"
	if err := s.db.UpsertCertificate(existing); err != nil {
		log.Printf("ACME observation upsert failed for %s: %v", cert.PrimaryDomain, err)
	}
}
