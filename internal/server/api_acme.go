package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/alert"
	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/config"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// ACME certificate issuance API (design in docs/guide/acme-design.md D9/D10/D12).
//
//	GET    /api/acme/certs                      list (metadata; PEM never appears in the response)
//	POST   /api/acme/certs                      create (audit acme_create)
//	PUT    /api/acme/certs/{id}                 update (audit acme_update)
//	DELETE /api/acme/certs/{id}                 delete (audit acme_delete; does not revoke)
//	POST   /api/acme/certs/{id}/issue           issue/re-issue immediately (audit acme_issue)
//	POST   /api/acme/certs/{id}/deploy          deploy immediately to bound agents (audit acme_deploy, D14)
//	GET    /api/acme/certs/{id}/download?part=  download PEM (part=key always audited)
//	GET    /api/acme/account                    account info (email/registration status)
//	PUT    /api/acme/account                    set email (audit acme_update)
//	GET/PUT /api/acme/config                    global renewal patrol interval (0 = disabled)

// handleACME dispatches /api/acme[...]
func (s *Server) handleACME(w http.ResponseWriter, r *http.Request) {
	// r.URL.Path is the full path (/api/acme/...) -- stripping the prefix must include /api.
	// Previously stripping "/acme" meant real requests never matched and all sub-paths returned 404,
	// while unit tests constructed requests directly with "/acme/certs" and could not catch it (found on a real machine 2026-10-02,
	// the same bug fixed in api_recordings.go on 2026-09-30)
	sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/acme"), "/")
	switch {
	case sub == "config":
		s.handleAcmeConfigAPI(w, r)
	case sub == "account":
		s.handleAcmeAccountAPI(w, r)
	case sub == "certs":
		switch r.Method {
		case http.MethodGet:
			s.handleAcmeList(w, r)
		case http.MethodPost:
			s.handleAcmeCreate(w, r)
		default:
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	case strings.HasPrefix(sub, "certs/"):
		rest := strings.TrimPrefix(sub, "certs/") // "{id}" / "{id}/issue" / "{id}/download"
		s.handleAcmeCertSub(w, r, rest)
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// handleAcmeCertSub dispatches /api/acme/certs/{id}[/{action}]
func (s *Server) handleAcmeCertSub(w http.ResponseWriter, r *http.Request, rest string) {
	switch {
	case strings.HasSuffix(rest, "/issue"):
		idStr := strings.TrimSuffix(rest, "/issue")
		s.handleAcmeIssue(w, r, idStr)
	case strings.HasSuffix(rest, "/deploy"):
		idStr := strings.TrimSuffix(rest, "/deploy")
		s.handleAcmeDeploy(w, r, idStr)
	case strings.HasSuffix(rest, "/download"):
		idStr := strings.TrimSuffix(rest, "/download")
		s.handleAcmeDownload(w, r, idStr)
	default:
		id, err := strconv.Atoi(rest)
		if err != nil || id <= 0 {
			s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
			return
		}
		switch r.Method {
		case http.MethodPut:
			s.handleAcmeUpdate(w, r, uint(id))
		case http.MethodDelete:
			s.handleAcmeDelete(w, r, uint(id))
		default:
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	}
}

// acmeCertInput is the create/update request body
type acmeCertInput struct {
	Domains         []string `json:"domains"`
	CADirectory     string   `json:"caDirectory"`
	AutoRenew       bool     `json:"autoRenew"`
	RenewBeforeDays *int     `json:"renewBeforeDays"` // pointer: nil uses the default 30; explicit 0 is invalid
	// Deploy targets (D14 multi-target, D-2026-10-12-3): empty array = unbound; each target
	// requires agentID + both absolute paths, at most one per certificate per agent
	DeployTargets []acmeDeployTargetInput `json:"deployTargets,omitempty"`
}

// acmeDeployTargetInput is a single deploy target input
type acmeDeployTargetInput struct {
	AgentID  string `json:"agentId"`
	CertPath string `json:"certPath"`
	KeyPath  string `json:"keyPath"`
}

var acmeDomainRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]*\.)+[a-zA-Z]{2,}$`)

// validateAcmeDomains validates the domain list (D12): non-empty; wildcard domains have the `*.` prefix stripped
// then pass the same regex as DNS record names (frontend uses the same rule for double-ended validation). Returns the normalized list
// (trim, remove spaces before the `*.` prefix).
func validateAcmeDomains(domains []string) ([]string, error) {
	if len(domains) == 0 {
		return nil, errString("at least one domain is required")
	}
	out := make([]string, 0, len(domains))
	for _, d := range domains {
		d = strings.TrimSpace(strings.ToLower(d))
		if d == "" {
			continue
		}
		name := strings.TrimPrefix(d, "*.")
		if !acmeDomainRe.MatchString(name) {
			return nil, errString("invalid domain: " + d)
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		return nil, errString("at least one domain is required")
	}
	return out, nil
}

// validateAcmeInput is full validation, returns (normalized domains, normalized CA directory, renewBeforeDays, error)
func validateAcmeInput(in acmeCertInput) ([]string, string, int, error) {
	domains, err := validateAcmeDomains(in.Domains)
	if err != nil {
		return nil, "", 0, err
	}
	ca := strings.ToLower(strings.TrimSpace(in.CADirectory))
	if ca == "" {
		ca = AcmeCADirectoryStaging // default staging avoids accidentally triggering production rate limits (D4)
	}
	if ca != AcmeCADirectoryStaging && ca != AcmeCADirectoryProduction {
		return nil, "", 0, errString("caDirectory must be staging or production")
	}
	days := 30
	if in.RenewBeforeDays != nil {
		days = *in.RenewBeforeDays
	}
	if days < 7 || days > 90 {
		return nil, "", 0, errString("renewBeforeDays must be in [7, 90]")
	}
	return domains, ca, days, nil
}

// validateAcmeDeployTargets validates the deploy target list (D14 multi-target, D-2026-10-12-3):
// ≤8 entries (the same order of magnitude as WorkflowMaxSteps as a sanity gate); each agentID is required and both paths
// must be absolute (same semantics as the file channel); a duplicate certificate+agent reports 400.
func validateAcmeDeployTargets(in acmeCertInput) ([]storage.AcmeDeployTarget, error) {
	if len(in.DeployTargets) > 8 {
		return nil, errString("at most 8 deploy targets are allowed")
	}
	seen := make(map[string]struct{}, len(in.DeployTargets))
	out := make([]storage.AcmeDeployTarget, 0, len(in.DeployTargets))
	for i := range in.DeployTargets {
		t := in.DeployTargets[i]
		agent := strings.TrimSpace(t.AgentID)
		if agent == "" {
			return nil, errString("deploy target requires agentId")
		}
		if !strings.HasPrefix(strings.TrimSpace(t.CertPath), "/") || !strings.HasPrefix(strings.TrimSpace(t.KeyPath), "/") {
			return nil, errString("deploy paths must be absolute")
		}
		if _, dup := seen[agent]; dup {
			return nil, errString("duplicate deploy target for agent " + agent)
		}
		seen[agent] = struct{}{}
		out = append(out, storage.AcmeDeployTarget{
			AgentID:  agent,
			CertPath: strings.TrimSpace(t.CertPath),
			KeyPath:  strings.TrimSpace(t.KeyPath),
		})
	}
	return out, nil
}

// acmeCertView is the response view (whitelisted fields; the three PEM segments never appear in the response, D9)
type acmeCertView struct {
	ID              uint      `json:"id"`
	Domains         []string  `json:"domains"`
	PrimaryDomain   string    `json:"primaryDomain"`
	CADirectory     string    `json:"caDirectory"`
	Status          string    `json:"status"`
	HasPrivateKey   bool      `json:"hasPrivateKey"`
	ExpiresAt       time.Time `json:"expiresAt"`
	RenewBeforeDays int       `json:"renewBeforeDays"`
	AutoRenew       bool      `json:"autoRenew"`
	LastRenewAt     int64     `json:"lastRenewAt"`
	LastStatus      string    `json:"lastStatus"`
	LastError       string    `json:"lastError"`
	CheckedAt       int64     `json:"checkedAt"`
	// Deploy targets and status (D14 multi-target, D-2026-10-12-3)
	DeployTargets []storage.AcmeDeployTarget `json:"deployTargets"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func toAcmeCertView(c *storage.AcmeCert, targets []storage.AcmeDeployTarget) acmeCertView {
	return acmeCertView{
		ID:              c.ID,
		Domains:         c.Domains,
		PrimaryDomain:   c.PrimaryDomain,
		CADirectory:     c.CADirectory,
		Status:          c.Status,
		HasPrivateKey:   c.PrivateKeyPEM != "",
		ExpiresAt:       c.ExpiresAt,
		RenewBeforeDays: c.RenewBeforeDays,
		AutoRenew:       c.AutoRenew,
		LastRenewAt:     c.LastRenewAt,
		LastStatus:      c.LastStatus,
		LastError:       c.LastError,
		CheckedAt:       c.CheckedAt,
		DeployTargets:   targets,
		CreatedAt:       c.CreatedAt,
		UpdatedAt:       c.UpdatedAt,
	}
}

// auditAcme records an audit (resourceType=acme_cert, resourceID=primary domain/{id})
func (s *Server) auditAcme(r *http.Request, action, resourceID string, details interface{}) {
	username := ""
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	s.audit.LogResource(username, action, audit.ResourceAcmeCert,
		resourceID, details, s.getClientIP(r), r.UserAgent())
}

func (s *Server) handleAcmeList(w http.ResponseWriter, r *http.Request) {
	list, err := s.db.ListAcmeCerts()
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to list ACME certificates")
		return
	}
	views := make([]acmeCertView, 0, len(list))
	for _, c := range list {
		targets, err := s.db.ListAcmeDeployTargets(c.ID)
		if err != nil {
			s.handleError(w, r, http.StatusInternalServerError, "failed to list ACME deploy targets")
			return
		}
		views = append(views, toAcmeCertView(c, targets))
	}
	s.writeJSON(w, http.StatusOK, views)
}

func (s *Server) handleAcmeCreate(w http.ResponseWriter, r *http.Request) {
	var in acmeCertInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}
	domains, ca, days, err := validateAcmeInput(in)
	if err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	targets, err := validateAcmeDeployTargets(in)
	if err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	cert := &storage.AcmeCert{
		Domains:         domains,
		PrimaryDomain:   domains[0],
		CADirectory:     ca,
		Status:          "pending",
		RenewBeforeDays: days,
		AutoRenew:       in.AutoRenew,
		LastStatus:      "never",
	}
	if err := s.db.CreateAcmeCert(cert); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to create ACME certificate config")
		return
	}
	if err := s.db.ReplaceAcmeDeployTargets(cert.ID, targets); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to save ACME deploy targets")
		return
	}
	s.auditAcme(r, "acme_create", cert.PrimaryDomain, in)
	s.writeJSON(w, http.StatusOK, toAcmeCertView(cert, targets))
}

func (s *Server) handleAcmeUpdate(w http.ResponseWriter, r *http.Request, id uint) {
	cert, err := s.db.GetAcmeCert(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "ACME certificate not found")
		return
	}
	var in acmeCertInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}
	domains, ca, days, err := validateAcmeInput(in)
	if err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	targets, err := validateAcmeDeployTargets(in)
	if err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	// After domain/CA changes the old output no longer corresponds; reset to pending issuance
	if !equalDomains(cert.Domains, domains) || cert.CADirectory != ca {
		cert.Status = "pending"
		cert.CertificatePEM, cert.IssuerPEM, cert.PrivateKeyPEM = "", "", ""
		cert.ExpiresAt = time.Time{}
		cert.LastStatus = "never"
		cert.LastError = ""
	}
	cert.Domains = domains
	cert.PrimaryDomain = domains[0]
	cert.CADirectory = ca
	cert.RenewBeforeDays = days
	cert.AutoRenew = in.AutoRenew
	if err := s.db.UpdateAcmeCert(cert); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to update ACME certificate config")
		return
	}
	if err := s.db.ReplaceAcmeDeployTargets(cert.ID, targets); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to save ACME deploy targets")
		return
	}
	s.auditAcme(r, "acme_update", cert.PrimaryDomain, in)
	s.writeJSON(w, http.StatusOK, toAcmeCertView(cert, targets))
}

func equalDomains(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (s *Server) handleAcmeDelete(w http.ResponseWriter, r *http.Request, id uint) {
	cert, err := s.db.GetAcmeCert(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "ACME certificate not found")
		return
	}
	// Delete local records only, do not revoke with the CA (D9)
	if err := s.db.DeleteAcmeCert(id); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to delete ACME certificate")
		return
	}
	s.auditAcme(r, "acme_delete", cert.PrimaryDomain, map[string]string{"caDirectory": cert.CADirectory})
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// handleAcmeIssue issues/re-issues immediately (synchronous): 503 if token is not configured (D12),
// other issuance failures are returned as-is with 400 carrying the lego error (the frontend shows details such as propagation timeout)
func (s *Server) handleAcmeIssue(w http.ResponseWriter, r *http.Request, idStr string) {
	if r.Method != http.MethodPost {
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	cert, err := s.db.GetAcmeCert(uint(id))
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "ACME certificate not found")
		return
	}
	if s.acme == nil || s.cfg == nil {
		s.handleError(w, r, http.StatusServiceUnavailable, "ACME issuer not configured")
		return
	}
	// DNS credential readiness is dispatched per ACME provider (D13, diverging semantically from the
	// Cloudflare check on the DNS management page); the error message reports which key is missing
	if ok, msg := s.acmeDNS().Ready(); !ok {
		s.handleError(w, r, http.StatusServiceUnavailable, msg)
		return
	}
	var notifCfg *config.NotificationConfig
	if s.cfg != nil {
		notifCfg = s.cfg.Notification
	}
	generator := alert.NewGenerator(s.db, s.notifier, notifCfg)
	if _, err := s.runACMEIssue(cert, generator, time.Now()); err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	s.auditAcme(r, "acme_issue", cert.PrimaryDomain, map[string]interface{}{
		"caDirectory": cert.CADirectory,
		"domains":     cert.Domains,
	})
	// targets is auxiliary view information: read failure degrades to an empty list (only the list endpoint reports 500)
	targets, _ := s.db.ListAcmeDeployTargets(cert.ID)
	s.writeJSON(w, http.StatusOK, toAcmeCertView(cert, targets))
}

// deployAcmeCert pushes the issued PEM to all bound targets (D14 multi-target,
// D-2026-10-12-3): two file.write per target (cert 0644 / key 0600,
// truncate overwrite), and deploy status is written back per target. A single target failure does not block other targets;
// only when all fail does it return the first error (the manual endpoint propagates it); the auto-trigger side after issuance only records
// each target's LastDeployError.
func (s *Server) deployAcmeCert(cert *storage.AcmeCert) error {
	targets, err := s.db.ListAcmeDeployTargets(cert.ID)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return errString("certificate has no deploy target")
	}
	if cert.CertificatePEM == "" || cert.PrivateKeyPEM == "" {
		return errString("certificate not issued yet")
	}
	now := time.Now().Unix()
	var firstErr error
	failed := 0
	for i := range targets {
		if err := s.deployAcmeTarget(cert, &targets[i], now); err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	// Only report an error externally when all fail (the manual endpoint propagates the first error with 502); partial success is treated as
	// deploy complete, and failed targets' status rows are visible in the response/page
	if failed == len(targets) {
		return firstErr
	}
	return nil
}

// deployAcmeTarget pushes a single target and writes back that row's deploy status
func (s *Server) deployAcmeTarget(cert *storage.AcmeCert, t *storage.AcmeDeployTarget, now int64) error {
	write := func(path, data string, mode float64) error {
		resp, err := s.CallAgent(t.AgentID, "file.write", map[string]interface{}{
			"path":     path,
			"data":     base64.StdEncoding.EncodeToString([]byte(data)),
			"truncate": true,
			"mode":     mode,
		})
		if err != nil {
			return fmt.Errorf("file.write %s: %w", path, err)
		}
		rpcResp, err := protocol.DecodeRPCResponse(resp)
		if err != nil || rpcResp.Status == "error" {
			return fmt.Errorf("file.write %s rejected by agent", path)
		}
		return nil
	}
	err := write(t.CertPath, cert.CertificatePEM, 0o644)
	if err == nil {
		err = write(t.KeyPath, cert.PrivateKeyPEM, 0o600)
	}
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	if uerr := s.db.UpdateAcmeDeployTargetStatus(t.ID, now, errMsg); uerr != nil && err == nil {
		return uerr
	}
	return err
}

// maybeDeployAcmeCert is the automatic deploy trigger after a successful issuance (D14): push only if targets are bound;
// on failure only record each target's LastDeployError (visible as a red mark in web), do not roll back issuance status, do not produce
// alerts -- avoiding alert storms in patrol scenarios.
func (s *Server) maybeDeployAcmeCert(cert *storage.AcmeCert) {
	targets, err := s.db.ListAcmeDeployTargets(cert.ID)
	if err != nil || len(targets) == 0 {
		return
	}
	if err := s.deployAcmeCert(cert); err != nil {
		log.Printf("ACME auto deploy for %s to %d target(s) failed: %v", cert.PrimaryDomain, len(targets), err)
	}
}

// handleAcmeDeploy is manual immediate deploy (D14 multi-target): 400 if unbound, 503 if all target
// agents are offline; a single target failure does not block other targets, and all failures propagate the first error with 502.
// On success (including partial success) audit acme_deploy (details contains each target's agentID and path,
// without PEM).
func (s *Server) handleAcmeDeploy(w http.ResponseWriter, r *http.Request, idStr string) {
	if r.Method != http.MethodPost {
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	cert, err := s.db.GetAcmeCert(uint(id))
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "ACME certificate not found")
		return
	}
	targets, err := s.db.ListAcmeDeployTargets(cert.ID)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to list ACME deploy targets")
		return
	}
	if len(targets) == 0 {
		s.handleError(w, r, http.StatusBadRequest, "certificate has no deploy target")
		return
	}
	online := false
	for i := range targets {
		if _, ok := s.registry.Get(targets[i].AgentID); ok {
			online = true
			break
		}
	}
	if !online {
		s.handleError(w, r, http.StatusServiceUnavailable, "deploy agent not online")
		return
	}
	if err := s.deployAcmeCert(cert); err != nil {
		s.handleError(w, r, http.StatusBadGateway, err.Error())
		return
	}
	details := make([]map[string]interface{}, 0, len(targets))
	updated, err := s.db.ListAcmeDeployTargets(cert.ID)
	if err != nil {
		updated = targets
	}
	for i := range updated {
		details = append(details, map[string]interface{}{
			"agentId":  updated[i].AgentID,
			"certPath": updated[i].CertPath,
			"keyPath":  updated[i].KeyPath,
			"ok":       updated[i].LastDeployError == "",
			"error":    updated[i].LastDeployError,
		})
	}
	s.auditAcme(r, "acme_deploy", cert.PrimaryDomain, map[string]interface{}{"targets": details})
	s.writeJSON(w, http.StatusOK, toAcmeCertView(cert, updated))
}

// handleAcmeDownload downloads PEM (D9): part=cert|issuer|key;
// key is always audited (private key leaves the store), cert/issuer are not.
func (s *Server) handleAcmeDownload(w http.ResponseWriter, r *http.Request, idStr string) {
	if r.Method != http.MethodGet {
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	cert, err := s.db.GetAcmeCert(uint(id))
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "ACME certificate not found")
		return
	}
	part := r.URL.Query().Get("part")
	if part == "" {
		part = "cert"
	}
	var body, filename string
	switch part {
	case "cert":
		body, filename = cert.CertificatePEM, cert.PrimaryDomain+".crt.pem"
	case "issuer":
		body, filename = cert.IssuerPEM, cert.PrimaryDomain+".issuer.pem"
	case "key":
		body, filename = cert.PrivateKeyPEM, cert.PrimaryDomain+".key.pem"
		s.auditAcme(r, "acme_download_key", cert.PrimaryDomain, map[string]string{"part": "key"})
	default:
		s.handleError(w, r, http.StatusBadRequest, "part must be cert, issuer or key")
		return
	}
	if body == "" {
		s.handleError(w, r, http.StatusNotFound, "certificate not issued yet")
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	_, _ = w.Write([]byte(body))
}

// handleAcmeAccountAPI account: GET returns registration status and email (private key not included);
// PUT sets email (audit acme_update; takes effect at registration/update on the next issuance)
func (s *Server) handleAcmeAccountAPI(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		acc, err := s.db.GetAcmeAccount()
		if err != nil {
			// Unregistered returns an empty account view (not an error -- guides the user to set email)
			s.writeJSON(w, http.StatusOK, map[string]interface{}{"registered": false})
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"registered":      true,
			"email":           acc.Email,
			"caDirectory":     acc.CADirectory,
			"registrationURI": acc.RegistrationURI,
		})
	case http.MethodPut:
		var req struct {
			Email string `json:"email"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
			return
		}
		email := strings.TrimSpace(req.Email)
		if email != "" && !acmeEmailRe.MatchString(email) {
			s.handleError(w, r, http.StatusBadRequest, "invalid email")
			return
		}
		if _, err := s.db.GetAcmeAccount(); err != nil {
			if err := s.db.SaveAcmeAccount(&storage.AcmeAccount{Email: email}); err != nil {
				s.handleError(w, r, http.StatusInternalServerError, "failed to save ACME account")
				return
			}
		} else if err := s.db.UpdateAcmeAccountEmail(email); err != nil {
			s.handleError(w, r, http.StatusInternalServerError, "failed to update ACME account")
			return
		}
		s.auditAcme(r, "acme_update", "account", map[string]string{"email": email})
		s.writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

var acmeEmailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// handleAcmeConfigAPI global renewal patrol config: GET returns the current interval and range;
// PUT validates then writes the Setting (0 = disabled) -- same shape as /api/ddns/config
func (s *Server) handleAcmeConfigAPI(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// the dns field is the ACME-perspective provider and credential readiness determination (D13,
		// diverging semantically from the Cloudflare-specific check at /api/dns/status on the DNS management page)
		dnsCfg := s.acmeDNS()
		provider := dnsCfg.Provider
		if provider == "" {
			provider = "cloudflare"
		}
		configured, _ := dnsCfg.Ready()
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"scan_interval_seconds": s.GetAcmeScanInterval(),
			"min":                   acmeMinIntervalSeconds,
			"max":                   acmeMaxIntervalSeconds,
			"default":               acmeDefaultInterval,
			"dns": map[string]interface{}{
				"provider":   provider,
				"configured": configured,
			},
		})
	case http.MethodPut:
		var req struct {
			ScanIntervalSeconds int `json:"scan_interval_seconds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
			return
		}
		if err := s.SetAcmeScanInterval(req.ScanIntervalSeconds); err != nil {
			s.handleError(w, r, http.StatusBadRequest, err.Error())
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"scan_interval_seconds": req.ScanIntervalSeconds,
		})
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}
