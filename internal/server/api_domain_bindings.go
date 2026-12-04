package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/dns"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Service domain binding API (see docs/guide/domain-binding-design.md for the design).
// DomainBinding is a first-class resource: registers the single source of truth for "domain -> agent target service",
// apply links each of the three auto switches independently (idempotent, repeatable).
//
//	GET    /api/domains?agent=xxx       list
//	GET    /api/domains/drift?agent=xxx drift check (D6, live, per-entry)
//	POST   /api/domains                 register/update (unique-domain upsert)
//	DELETE /api/domains/{domain}        delete the registration (D8: delivered artifacts are left untouched)
//	POST   /api/domains/{domain}/apply  run the linkage
//
// The agent-side domains.list RPC (D7) is in phase P1.

var (
	domainBindingRe = regexp.MustCompile(
		`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
	// Two target forms (D2): host:port or docker://service-name[:port]
	domainTargetHostRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*:[0-9]{1,5}$`)
	domainTargetDockerRe = regexp.MustCompile(`^docker://[A-Za-z0-9][A-Za-z0-9_.-]*(:[0-9]{1,5})?$`)
)

type domainBindingPayload struct {
	Domain    string `json:"domain"`
	AgentID   string `json:"agentId"`
	Target    string `json:"target"`
	Enabled   *bool  `json:"enabled"`
	AutoDNS   *bool  `json:"autoDns"`
	AutoProxy *bool  `json:"autoProxy"`
	AutoCert  *bool  `json:"autoCert"`
}

func validateDomainBinding(p *domainBindingPayload) error {
	if !domainBindingRe.MatchString(p.Domain) {
		return errDomainBindingInput("invalid domain (lowercase, at least two labels)")
	}
	if p.AgentID == "" {
		return errDomainBindingInput("agentId is required")
	}
	if !domainTargetHostRe.MatchString(p.Target) && !domainTargetDockerRe.MatchString(p.Target) {
		return errDomainBindingInput("invalid target (host:port or docker://name[:port])")
	}
	return nil
}

type errDomainBindingInput string

func (e errDomainBindingInput) Error() string { return string(e) }

// handleDomainBindings is the /api/domains entry point
func (s *Server) handleDomainBindings(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/domains")
	switch {
	case path == "" || path == "/":
		if r.Method == http.MethodGet {
			s.handleDomainBindingsList(w, r)
			return
		}
		if r.Method == http.MethodPost {
			s.handleDomainBindingSave(w, r)
			return
		}
	case path == "/drift":
		if r.Method == http.MethodGet {
			s.handleDomainBindingsDrift(w, r)
			return
		}
	case strings.HasSuffix(path, "/apply"):
		if r.Method == http.MethodPost {
			s.handleDomainBindingApply(w, r, strings.TrimSuffix(strings.TrimPrefix(path, "/"), "/apply"))
			return
		}
	default:
		if r.Method == http.MethodDelete {
			s.handleDomainBindingDelete(w, r, strings.TrimPrefix(path, "/"))
			return
		}
	}
	s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
}

// handleDomainBindingsList lists; ?agent=xxx filters
func (s *Server) handleDomainBindingsList(w http.ResponseWriter, r *http.Request) {
	var list []*storage.DomainBinding
	var err error
	if agentID := r.URL.Query().Get("agent"); agentID != "" {
		list, err = s.db.ListDomainBindingsByAgent(agentID)
	} else {
		list, err = s.db.ListDomainBindings()
	}
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to list domain bindings")
		return
	}
	s.writeList(w, list, len(list))
}

// domainDriftCheck is the drift result of a single linkage (D6 details in the design doc):
// ok means no drift / status means confirmed drift (missing|mismatch|foreign, with expected/actual) /
// error means the check failed and is undecidable - three-state semantics, red/yellow in the frontend
type domainDriftCheck struct {
	Checked  bool   `json:"checked"` // checked only when auto* is on
	OK       bool   `json:"ok"`
	Status   string `json:"status,omitempty"` // missing / mismatch / foreign
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
	Error    string `json:"error,omitempty"`
}

// domainDriftReport is the three-way check report for a single binding
type domainDriftReport struct {
	Domain  string           `json:"domain"`
	Enabled bool             `json:"enabled"` // false = the whole entry not checked
	DNS     domainDriftCheck `json:"dns"`
	Proxy   domainDriftCheck `json:"proxy"`
	Cert    domainDriftCheck `json:"cert"`
}

// handleDomainBindingsDrift is the drift check (D6): drift = the gap between the state promised by the auto*
// switches and the actual state - a switch off means no promise and no drift (checked=false); enabled=false skips the whole entry.
// Checks run live, per entry (DNS hits the provider API, proxy hits the agent RPC), so it is independent of the list endpoint,
// triggered on demand, not embedded in the list.
func (s *Server) handleDomainBindingsDrift(w http.ResponseWriter, r *http.Request) {
	var list []*storage.DomainBinding
	var err error
	if agentID := r.URL.Query().Get("agent"); agentID != "" {
		list, err = s.db.ListDomainBindingsByAgent(agentID)
	} else {
		list, err = s.db.ListDomainBindings()
	}
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to list domain bindings")
		return
	}
	items := make([]domainDriftReport, 0, len(list))
	for _, b := range list {
		rep := domainDriftReport{Domain: b.Domain, Enabled: b.Enabled}
		if b.Enabled {
			if b.AutoDNS {
				rep.DNS = s.checkBindingDNS(b)
			}
			if b.AutoProxy {
				rep.Proxy = s.checkBindingProxy(b)
			}
			if b.AutoCert {
				rep.Cert = s.checkBindingCert(b)
			}
		}
		items = append(items, rep)
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"items": items, "checkedAt": time.Now().Unix(),
	})
}

// checkBindingDNS: expected = the agent's registered primary address (same source as applyBindingDNS);
// actual = the domain's A record in the provider
func (s *Server) checkBindingDNS(b *storage.DomainBinding) domainDriftCheck {
	c := domainDriftCheck{Checked: true}
	if s.dns == nil {
		c.Error = "DNS provider not configured"
		return c
	}
	agent, err := s.db.GetAgent(b.AgentID)
	if err != nil {
		c.Error = "agent not found: " + b.AgentID
		return c
	}
	if agent.IP == "" {
		c.Error = "agent has no registered address"
		return c
	}
	c.Expected = agent.IP
	ctx := context.Background()
	zone, err := findDNSZoneForDomain(s.dns, ctx, b.Domain)
	if err != nil {
		c.Error = "zone lookup failed: " + err.Error()
		return c
	}
	rec, err := findDNSRecordInZone(s.dns, ctx, zone.ID, "A", b.Domain)
	if err != nil {
		c.Error = "record lookup failed: " + err.Error()
		return c
	}
	switch {
	case rec == nil:
		c.Status = "missing"
	case rec.Content != agent.IP:
		c.Status = "mismatch"
		c.Actual = rec.Content
	default:
		c.OK = true
	}
	return c
}

// checkBindingProxy looks up the site via site.get; a "site not found" error confirms it was never delivered,
// other RPC errors mean the check failed; if the site exists, compare upstream (docker:// normalized) and serverNames
func (s *Server) checkBindingProxy(b *storage.DomainBinding) domainDriftCheck {
	c := domainDriftCheck{Checked: true}
	expected := strings.TrimPrefix(b.Target, "docker://")
	c.Expected = expected
	resp, err := s.CallAgent(b.AgentID, s.proxyRPCPrefix(b.AgentID)+"site.get",
		map[string]interface{}{"name": bindingSiteName(b.Domain)})
	if err != nil {
		c.Error = "agent unreachable: " + err.Error()
		return c
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		c.Error = "invalid agent response"
		return c
	}
	if rpcResp.Status == "error" {
		if strings.Contains(rpcResp.Error, "site not found") {
			c.Status = "missing"
			return c
		}
		c.Error = rpcResp.Error
		if c.Error == "" {
			c.Error = "agent rejected the operation"
		}
		return c
	}
	data, _ := rpcResp.Data.(map[string]interface{})
	site, _ := data["site"].(map[string]interface{})
	upstream, _ := site["upstream"].(string)
	switch {
	case upstream == "":
		c.Status = "mismatch"
		c.Actual = "(no upstream in site data)"
	case upstream != expected:
		c.Status = "mismatch"
		c.Actual = upstream
	case !serverNamesContain(site["serverNames"], b.Domain):
		c.Status = "mismatch"
		c.Actual = upstream + " (serverNames missing " + b.Domain + ")"
	default:
		c.OK = true
	}
	return c
}

// checkBindingCert: a missing monitor entry -> missing, occupied by another agent -> foreign (inventory Domain)
func (s *Server) checkBindingCert(b *storage.DomainBinding) domainDriftCheck {
	c := domainDriftCheck{Checked: true, Expected: b.AgentID}
	existing, err := s.db.GetDomainByName(b.Domain)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			c.Status = "missing"
			return c
		}
		c.Error = "lookup failed: " + err.Error()
		return c
	}
	if existing.AgentID == nil || *existing.AgentID != b.AgentID {
		c.Status = "foreign"
		if existing.AgentID != nil {
			c.Actual = *existing.AgentID
		} else {
			c.Actual = "(unassigned)"
		}
		return c
	}
	c.OK = true
	return c
}

// serverNamesContain reports whether serverNames ([]interface{}) in the RPC data contains domain
// (case-insensitive, same rule as the name comparison in findDNSRecordInZone)
func serverNamesContain(v interface{}, domain string) bool {
	list, ok := v.([]interface{})
	if !ok {
		return false
	}
	for _, item := range list {
		if s, ok := item.(string); ok && strings.EqualFold(s, domain) {
			return true
		}
	}
	return false
}

// handleDomainBindingSave registers/updates
func (s *Server) handleDomainBindingSave(w http.ResponseWriter, r *http.Request) {
	var p domainBindingPayload
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}
	if err := validateDomainBinding(&p); err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	// The agent must already be registered (the binding points to a real node)
	if _, err := s.db.GetAgent(p.AgentID); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "agent not found: "+p.AgentID)
		return
	}

	b := &storage.DomainBinding{
		Domain: p.Domain, AgentID: p.AgentID, Target: p.Target,
		Enabled: boolOrTrue(p.Enabled), AutoDNS: boolOrTrue(p.AutoDNS),
		AutoProxy: boolOrTrue(p.AutoProxy), AutoCert: boolOrTrue(p.AutoCert),
	}
	if err := s.db.SaveDomainBinding(b); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to save domain binding")
		return
	}

	s.auditDomainBinding(r, audit.ActionUpdate, p.Domain, map[string]interface{}{
		"agent": p.AgentID, "target": p.Target,
		"autoDns": b.AutoDNS, "autoProxy": b.AutoProxy, "autoCert": b.AutoCert,
	})
	s.writeJSON(w, http.StatusOK, b)
}

// handleDomainBindingDelete deletes the registration (D8)
func (s *Server) handleDomainBindingDelete(w http.ResponseWriter, r *http.Request, domain string) {
	if _, err := s.db.GetDomainBinding(domain); err != nil {
		s.handleError(w, r, http.StatusNotFound, "Domain binding not found")
		return
	}
	if err := s.db.DeleteDomainBinding(domain); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to delete domain binding")
		return
	}
	s.auditDomainBinding(r, audit.ActionDelete, domain, map[string]interface{}{})
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"message": "binding deleted; DNS records / proxy sites / cert monitor entries are left as-is (clean up manually)",
	})
}

// domainApplyStep is a single linkage step result
type domainApplyStep struct {
	Name string `json:"name"` // dns / proxy / cert
	OK   bool   `json:"ok"`
	Err  string `json:"error,omitempty"`
}

// handleDomainBindingApply runs the linkage: executes each item per its auto* switch and aggregates the write-back
func (s *Server) handleDomainBindingApply(w http.ResponseWriter, r *http.Request, domain string) {
	b, err := s.db.GetDomainBinding(domain)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "Domain binding not found")
		return
	}
	if !b.Enabled {
		s.handleError(w, r, http.StatusBadRequest, "binding is disabled")
		return
	}

	steps := s.applyDomainBinding(b)

	status, lastErr := "ok", ""
	for _, st := range steps {
		if !st.OK {
			status = "failed"
			lastErr = st.Name + ": " + st.Err
		}
	}
	if len(steps) == 0 {
		status, lastErr = "failed", "no auto* switch enabled"
	}
	_ = s.db.UpdateDomainBindingApply(domain, status, lastErr, time.Now().Unix())

	s.auditDomainBinding(r, audit.ActionUpdate, domain, map[string]interface{}{
		"apply": status, "steps": steps,
	})
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"domain": domain, "status": status, "steps": steps,
	})
}

// applyDomainBinding runs the three linkages on demand; they are independent of each other (one failure does not block the rest)
func (s *Server) applyDomainBinding(b *storage.DomainBinding) []domainApplyStep {
	var steps []domainApplyStep
	if b.AutoDNS {
		steps = append(steps, s.applyBindingDNS(b))
	}
	if b.AutoProxy {
		steps = append(steps, s.applyBindingProxy(b))
	}
	if b.AutoCert {
		steps = append(steps, s.applyBindingCert(b))
	}
	return steps
}

// applyBindingDNS creates/modifies the A record (D3: content = the agent's registered primary address).
// If the record exists and already matches, it is a no-op (idempotent); updates keep the original TTL/Proxied (same rule as DDNS).
func (s *Server) applyBindingDNS(b *storage.DomainBinding) domainApplyStep {
	step := domainApplyStep{Name: "dns"}
	if s.dns == nil {
		step.Err = "DNS provider not configured"
		return step
	}
	agent, err := s.db.GetAgent(b.AgentID)
	if err != nil {
		step.Err = "agent not found: " + b.AgentID
		return step
	}
	if agent.IP == "" {
		step.Err = "agent has no registered address"
		return step
	}
	ctx := context.Background()

	zone, err := findDNSZoneForDomain(s.dns, ctx, b.Domain)
	if err != nil {
		step.Err = "zone lookup failed: " + err.Error()
		return step
	}

	rec, err := findDNSRecordInZone(s.dns, ctx, zone.ID, "A", b.Domain)
	if err != nil {
		step.Err = "record lookup failed: " + err.Error()
		return step
	}
	if rec == nil {
		input := dns.RecordInput{Type: "A", Name: b.Domain, Content: agent.IP}
		if _, err := s.dns.CreateRecord(ctx, zone.ID, input); err != nil {
			step.Err = "create record failed: " + err.Error()
			return step
		}
		step.OK = true
		return step
	}
	if rec.Content == agent.IP {
		step.OK = true // already matches, quiet idempotence
		return step
	}
	input := dns.RecordInput{Type: "A", Name: b.Domain, Content: agent.IP, TTL: rec.TTL, Proxied: rec.Proxied}
	if _, err := s.dns.UpdateRecord(ctx, zone.ID, rec.ID, input); err != nil {
		step.Err = "update record failed: " + err.Error()
		return step
	}
	step.OK = true
	return step
}

// applyBindingProxy delivers the reverse-proxy site (D4: reuses P1 site.apply, the server purely forwards).
// The name in docker://name[:port] is the service name resolvable within the agent host's docker network.
func (s *Server) applyBindingProxy(b *storage.DomainBinding) domainApplyStep {
	step := domainApplyStep{Name: "proxy"}
	upstream := strings.TrimPrefix(b.Target, "docker://")
	site := map[string]interface{}{
		"name":        bindingSiteName(b.Domain),
		"serverNames": []string{b.Domain},
		"upstream":    upstream,
	}
	resp, err := s.CallAgent(b.AgentID, s.proxyRPCPrefix(b.AgentID)+"site.apply",
		map[string]interface{}{"site": site})
	if err != nil {
		step.Err = "agent unreachable: " + err.Error()
		return step
	}
	rpcResp, err := protocol.DecodeRPCResponse(resp)
	if err != nil {
		step.Err = "invalid agent response"
		return step
	}
	if rpcResp.Status == "error" {
		step.Err = rpcResp.Error
		if step.Err == "" {
			step.Err = "agent rejected the operation"
		}
		return step
	}
	step.OK = true
	return step
}

// applyBindingCert enrolls into certificate monitoring (D5: the inventory Domain is the probe domain list;
// if it exists, calibrate ownership; if missing, create a pending record)
func (s *Server) applyBindingCert(b *storage.DomainBinding) domainApplyStep {
	step := domainApplyStep{Name: "cert"}
	existing, err := s.db.GetDomainByName(b.Domain)
	if err == nil && existing != nil {
		if existing.AgentID == nil || *existing.AgentID != b.AgentID {
			if err := s.db.UpdateDomainAgentID(existing.ID, b.AgentID); err != nil {
				step.Err = "rebind existing domain failed: " + err.Error()
				return step
			}
		}
		step.OK = true
		return step
	}
	d := &storage.Domain{ID: b.Domain, Domain: b.Domain, Status: "pending"}
	agentID := b.AgentID
	d.AgentID = &agentID
	if err := s.db.UpsertDomain(d); err != nil {
		step.Err = "create monitor entry failed: " + err.Error()
		return step
	}
	step.OK = true
	return step
}

// bindingSiteName maps a domain to a site name (same rule as proxySiteNameRe: dots become dashes)
func bindingSiteName(domain string) string {
	return strings.ReplaceAll(domain, ".", "-")
}

// findDNSZoneForDomain matches the zone by longest suffix (blog.example.com -> example.com)
func findDNSZoneForDomain(p dns.Provider, ctx context.Context, domain string) (*dns.Zone, error) {
	zones, err := p.ListZones(ctx)
	if err != nil {
		return nil, err
	}
	var best *dns.Zone
	for i := range zones {
		z := zones[i]
		if !strings.HasSuffix(domain, z.Name) {
			continue
		}
		if best == nil || len(z.Name) > len(best.Name) {
			best = &z
		}
	}
	if best == nil {
		return nil, errDomainBindingInput("no DNS zone matches " + domain)
	}
	return best, nil
}

// findDNSRecordInZone pages through all type records under the zone, looking for a name match (case-insensitive)
func findDNSRecordInZone(p dns.Provider, ctx context.Context, zoneID, recordType, name string) (*dns.Record, error) {
	for page := 1; ; page++ {
		rp, err := p.ListRecords(ctx, zoneID, recordType, page)
		if err != nil {
			return nil, err
		}
		for i := range rp.Records {
			if strings.EqualFold(rp.Records[i].Name, name) {
				return &rp.Records[i], nil
			}
		}
		if page >= rp.TotalPage {
			return nil, nil
		}
	}
}

func boolOrTrue(v *bool) bool {
	if v == nil {
		return true
	}
	return *v
}

// handleAgentDomainsAPI is the D7 agent domain reference: the /agents/{id}/domains list and
// the /agents/{id}/domains/snippet config snippet (rest has the form "{agentID}/domains...").
// Zero agent protocol changes - the list's source of truth is the server DB, and consumers are humans/scripts/config generation.
func (s *Server) handleAgentDomainsAPI(w http.ResponseWriter, r *http.Request, rest string) {
	idx := strings.Index(rest, "/domains")
	agentID, sub := rest[:idx], rest[idx+len("/domains"):]
	// List first: DB failure -> 500; agent does not exist -> 404 (distinguishes an empty list from a bad id)
	list, err := s.db.ListDomainBindingsByAgent(agentID)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to list domain bindings")
		return
	}
	if _, err := s.db.GetAgent(agentID); err != nil {
		s.handleError(w, r, http.StatusNotFound, "Agent not found")
		return
	}
	if r.Method != http.MethodGet {
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	if sub == "/snippet" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte(domainBindingsSnippet(agentID, list)))
		return
	}
	if sub != "" && sub != "/" {
		s.handleError(w, r, http.StatusNotFound, "Not found")
		return
	}
	s.writeList(w, list, len(list))
}

// domainBindingsSnippet is the config snippet (text/plain): env lines + nginx server_name lines,
// enabled bindings only - one curl away, any service on the agent can source/copy it
func domainBindingsSnippet(agentID string, list []*storage.DomainBinding) string {
	var domains []string
	for _, b := range list {
		if b.Enabled {
			domains = append(domains, b.Domain)
		}
	}
	var sb strings.Builder
	sb.WriteString("# cockpit domains for agent " + agentID +
		" (generated " + time.Now().UTC().Format(time.RFC3339) + ")\n")
	if len(domains) == 0 {
		sb.WriteString("# no enabled domain bindings\n")
		return sb.String()
	}
	sb.WriteString("COCKPIT_AGENT_DOMAINS=\"" + strings.Join(domains, " ") + "\"\n")
	sb.WriteString("\n# nginx\n")
	for _, d := range domains {
		sb.WriteString("server_name " + d + ";\n")
	}
	return sb.String()
}

func (s *Server) auditDomainBinding(r *http.Request, action, domain string, details map[string]interface{}) {
	username := "unknown"
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	details["domain"] = domain
	s.audit.LogResource(username, action, audit.ResourceDomainBinding, domain,
		details, s.getClientIP(r), r.UserAgent())
}
