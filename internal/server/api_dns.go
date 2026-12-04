package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/dns"
)

// DNS management API (see docs/guide/dns-design.md). The server talks to Cloudflare
// API v4 directly; the Agent is not involved; zones and records are both sourced from the Cloudflare side and not persisted.
//
//	GET    /api/dns/status                       config probe (returns a boolean only, no token)
//	GET    /api/dns/zones                        zone list (in_cmdb annotation + reverse reconciliation orphans)
//	GET    /api/dns/zones/{zid}/records?type=&page=   paginated records
//	POST   /api/dns/zones/{zid}/records          create a record (audited as dns_create + registry linkage)
//	PUT    /api/dns/zones/{zid}/records/{rid}    update a record (audited as dns_update + registry linkage)
//	DELETE /api/dns/zones/{zid}/records/{rid}    delete a record (audited as dns_delete + registry linkage)
//	GET    /api/dns/zones/{zid}/records/export   bulk export (M4, audited as dns_export)
//	POST   /api/dns/zones/{zid}/records/import   bulk import (M4, audited as dns_import + registry linkage)
//	POST   /api/dns/zones/{zid}/cmdb             register a zone into the Domain registry (audited as dns_cmdb_register)
//	DELETE /api/dns/zones/{zid}/cmdb             registry removal (DNS-sourced rows only; audited as dns_cmdb_unregister)

// dnsZoneOut is a zone list response row (in_cmdb = whether the domain is in the Domain table, read-only linkage)
type dnsZoneOut struct {
	dns.Zone
	InCMDB bool `json:"in_cmdb"`
}

// handleDNS dispatches /api/dns and its subpaths
func (s *Server) handleDNS(w http.ResponseWriter, r *http.Request) {
	// When entering via serveAPI, r.URL.Path carries the /api prefix; it must be stripped before matching (otherwise everything
	// falls into the 404 fallback and the Web DNS page is unusable; same class of defect as handleRecordings,
	// found during on-machine acceptance on 2026-09-30)
	sub := strings.Trim(strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api"), "/dns"), "/")
	switch {
	case sub == "status":
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"configured": s.dns != nil,
			"provider":   s.dnsProviderName(),
		})
	case sub == "zones":
		s.handleDNSZones(w, r)
	case strings.HasPrefix(sub, "zones/"):
		s.handleDNSZoneRecords(w, r, strings.TrimPrefix(sub, "zones/"))
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// dnsProviderName returns the current dns.provider name (empty = cloudflare for backward compatibility, D11)
func (s *Server) dnsProviderName() string {
	if s.cfg == nil || s.cfg.DNS == nil || s.cfg.DNS.Provider == "" {
		return "cloudflare"
	}
	return s.cfg.DNS.Provider
}

// requireDNS returns a uniform 503 + guidance when credentials are not configured (D2/D7/D16: each provider reports its own
// keys; the message contains no credential values)
func (s *Server) requireDNS(w http.ResponseWriter, r *http.Request) dns.Provider {
	if s.dns == nil {
		var msg string
		switch name := s.dnsProviderName(); name {
		case "dnspod":
			msg = "DNS provider not configured: set dns.dnspod.login_token in config.yaml or DNSPOD_LOGIN_TOKEN env"
		case "alidns":
			msg = "DNS provider not configured: set dns.alidns.access_key and secret_key in config.yaml or ALIYUN_ACCESS_KEY / ALIYUN_ACCESS_KEY_SECRET env"
		case "cloudflare":
			msg = "DNS provider not configured: set dns.cloudflare.api_token in config.yaml or CLOUDFLARE_API_TOKEN env"
		default:
			msg = fmt.Sprintf("unknown DNS provider %q: set dns.provider to cloudflare, dnspod or alidns", name)
		}
		s.handleError(w, r, http.StatusServiceUnavailable, msg)
		return nil
	}
	return s.dns
}

// handleDNSZones handles GET /api/dns/zones - pulls the zone list and annotates it against the Domain table
func (s *Server) handleDNSZones(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	provider := s.requireDNS(w, r)
	if provider == nil {
		return
	}
	zones, err := provider.ListZones(r.Context())
	if err != nil {
		s.handleDNSUpstreamError(w, r, err)
		return
	}
	cmdb := map[string]bool{}
	if domains, err := s.db.ListDomains(); err == nil {
		for _, d := range domains {
			cmdb[strings.ToLower(strings.TrimSuffix(d.Domain, "."))] = true
		}
	}
	out := make([]dnsZoneOut, 0, len(zones))
	for _, z := range zones {
		out = append(out, dnsZoneOut{Zone: z, InCMDB: cmdb[strings.ToLower(z.Name)]})
	}
	// The {data} wrapper aligns with the web getDNSZones resp.data destructuring (P0 response-structure consistency);
	// M3 reverse reconciliation: orphans = DNS-sourced rows in the registry no longer in the zone list (D20)
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"data":    out,
		"orphans": s.listDNSOrphans(zones),
	})
}

// handleDNSZoneRecords handles /api/dns/zones/{zid}/records[/{rid}] and
// /api/dns/zones/{zid}/cmdb (M3 write linkage, api_dns_cmdb.go)
func (s *Server) handleDNSZoneRecords(w http.ResponseWriter, r *http.Request, sub string) {
	// sub has the form: {zid}/records[/{rid}] or {zid}/cmdb
	parts := strings.Split(strings.Trim(sub, "/"), "/")
	if len(parts) < 2 || parts[0] == "" {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	zoneID := parts[0]
	if parts[1] == "cmdb" {
		if len(parts) != 2 {
			s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
			return
		}
		s.handleDNSZoneCMDB(w, r, zoneID)
		return
	}
	if parts[1] != "records" {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	if len(parts) == 2 {
		switch r.Method {
		case http.MethodGet:
			s.handleDNSRecordsList(w, r, zoneID)
		case http.MethodPost:
			s.handleDNSRecordCreate(w, r, zoneID)
		default:
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}
	if len(parts) != 3 || parts[2] == "" {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	// M4 bulk import/export: export/import are reserved words under records (all three providers'
	// record IDs are hex/numeric strings, so no collision surface; mismatched methods get 405, D21)
	switch parts[2] {
	case "export":
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleDNSRecordsExport(w, r, zoneID)
	case "import":
		if r.Method != http.MethodPost {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleDNSRecordsImport(w, r, zoneID)
	default:
		recordID := parts[2]
		switch r.Method {
		case http.MethodPut:
			s.handleDNSRecordUpdate(w, r, zoneID, recordID)
		case http.MethodDelete:
			s.handleDNSRecordDelete(w, r, zoneID, recordID)
		default:
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		}
	}
}

// handleDNSRecordsList GET records?type=&page=
func (s *Server) handleDNSRecordsList(w http.ResponseWriter, r *http.Request, zoneID string) {
	provider := s.requireDNS(w, r)
	if provider == nil {
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	result, err := provider.ListRecords(r.Context(), zoneID, r.URL.Query().Get("type"), page)
	if err != nil {
		s.handleDNSUpstreamError(w, r, err)
		return
	}
	// The {data} wrapper aligns with the web getDNSRecords resp.data destructuring (P0 response-structure consistency)
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"data": result})
}

// handleDNSRecordCreate POST records
func (s *Server) handleDNSRecordCreate(w http.ResponseWriter, r *http.Request, zoneID string) {
	provider := s.requireDNS(w, r)
	if provider == nil {
		return
	}
	var input dns.RecordInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "invalid JSON body")
		return
	}
	rec, err := provider.CreateRecord(r.Context(), zoneID, input)
	if err != nil {
		s.handleDNSUpstreamError(w, r, err)
		return
	}
	// M3 write linkage: after a DNS record is created successfully, register it in the registry as a follower (failures only log, no rollback, D20)
	s.linkDNSRecordDomain("create", zoneID, rec)
	s.auditDNS(r, "dns_create", zoneID, input.Name, input)
	s.writeJSON(w, http.StatusOK, rec)
}

// handleDNSRecordUpdate PUT records/{rid}
func (s *Server) handleDNSRecordUpdate(w http.ResponseWriter, r *http.Request, zoneID, recordID string) {
	provider := s.requireDNS(w, r)
	if provider == nil {
		return
	}
	var input dns.RecordInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "invalid JSON body")
		return
	}
	rec, err := provider.UpdateRecord(r.Context(), zoneID, recordID, input)
	if err != nil {
		s.handleDNSUpstreamError(w, r, err)
		return
	}
	// M3 write linkage: after an update, the registry row follows the latest name/type (in-place upsert via deterministic ID, D19)
	s.linkDNSRecordDomain("update", zoneID, rec)
	s.auditDNS(r, "dns_update", zoneID, input.Name, input)
	s.writeJSON(w, http.StatusOK, rec)
}

// handleDNSRecordDelete DELETE records/{rid}
func (s *Server) handleDNSRecordDelete(w http.ResponseWriter, r *http.Request, zoneID, recordID string) {
	provider := s.requireDNS(w, r)
	if provider == nil {
		return
	}
	if err := provider.DeleteRecord(r.Context(), zoneID, recordID); err != nil {
		s.handleDNSUpstreamError(w, r, err)
		return
	}
	// M3 write linkage: after a record is deleted, the registry row is removed too (idempotent; type filtering is inside the linkage function)
	s.unlinkDNSRecordDomain(zoneID, recordID)
	s.auditDNS(r, "dns_delete", zoneID, recordID, nil)
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"deleted": true})
}

// dnsImportMaxRecords is the per-import limit (guards against a mistakenly huge file overwhelming the upstream and quota, D24)
const dnsImportMaxRecords = 500

// fetchAllDNSRecords pages through all records (M4: shared by export aggregation and import state comparison;
// TotalPage is already normalized by the client; an empty zone's TotalPage 0/1 both terminate after the first page)
func fetchAllDNSRecords(ctx context.Context, provider dns.Provider, zoneID string) ([]dns.Record, error) {
	var all []dns.Record
	for page := 1; ; page++ {
		result, err := provider.ListRecords(ctx, zoneID, "", page)
		if err != nil {
			return nil, err
		}
		all = append(all, result.Records...)
		if page >= result.TotalPage {
			break
		}
	}
	return all, nil
}

// handleDNSRecordsExport handles GET records/export (M4 D22): pages through everything and aggregates into the portable
// RecordInput form (no provider id/locked), so the exported file can serve directly as import input;
// GET does not pass through the audit middleware, so following the content-audit precedent (recordings cast) it manually logs dns_export
func (s *Server) handleDNSRecordsExport(w http.ResponseWriter, r *http.Request, zoneID string) {
	provider := s.requireDNS(w, r)
	if provider == nil {
		return
	}
	records, err := fetchAllDNSRecords(r.Context(), provider, zoneID)
	if err != nil {
		s.handleDNSUpstreamError(w, r, err)
		return
	}
	out := make([]dns.RecordInput, 0, len(records))
	for _, rec := range records {
		out = append(out, dns.RecordInput{
			Type: rec.Type, Name: rec.Name, Content: rec.Content,
			TTL: rec.TTL, Proxied: rec.Proxied,
		})
	}
	s.auditDNS(r, "dns_export", zoneID, "export", map[string]int{"count": len(out)})
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"zone_id":  zoneID,
		"provider": s.dnsProviderName(),
		"count":    len(out),
		"records":  out,
	})
}

// dnsRecordMatchKey is the import match key (D23): normalized name (trim whitespace/trailing dot/lowercase) +
// uppercased type + content trimmed of whitespace, exact
func dnsRecordMatchKey(name, recordType, content string) string {
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	return strings.ToUpper(strings.TrimSpace(recordType)) + "|" + name + "|" + strings.TrimSpace(content)
}

// dnsImportFailed is the per-entry upstream failure detail (D24)
type dnsImportFailed struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
	Error string `json:"error"`
}

// handleDNSRecordsImport handles POST records/import (M4 D23/D24): body
// {records:[RecordInput...]}; validates the whole batch first (any invalid entry -> 400) then per-entry
// match-create/update/skip; a single upstream failure does not abort; created/updated go through the M3 registry linkage
func (s *Server) handleDNSRecordsImport(w http.ResponseWriter, r *http.Request, zoneID string) {
	provider := s.requireDNS(w, r)
	if provider == nil {
		return
	}
	var req struct {
		Records []dns.RecordInput `json:"records"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(req.Records) == 0 {
		s.handleError(w, r, http.StatusBadRequest, "records must not be empty")
		return
	}
	if len(req.Records) > dnsImportMaxRecords {
		s.handleError(w, r, http.StatusBadRequest,
			fmt.Sprintf("too many records: %d exceeds limit %d", len(req.Records), dnsImportMaxRecords))
		return
	}
	// Validate the whole batch before hitting the upstream: errors carry the index, at most 5 listed (D24)
	var invalid []string
	for i, in := range req.Records {
		if err := dns.ValidateInput(in); err != nil && len(invalid) < 5 {
			invalid = append(invalid, fmt.Sprintf("records[%d]: %v", i, err))
		}
	}
	if len(invalid) > 0 {
		s.handleError(w, r, http.StatusBadRequest,
			fmt.Sprintf("invalid records: %s", strings.Join(invalid, "; ")))
		return
	}
	existing, err := fetchAllDNSRecords(r.Context(), provider, zoneID)
	if err != nil {
		s.handleDNSUpstreamError(w, r, err)
		return
	}
	byKey := make(map[string]*dns.Record, len(existing))
	for i := range existing {
		byKey[dnsRecordMatchKey(existing[i].Name, existing[i].Type, existing[i].Content)] = &existing[i]
	}
	isCF := s.dnsProviderName() == "cloudflare"
	created, updated, skipped := 0, 0, 0
	var failed []dnsImportFailed
	for i, in := range req.Records {
		key := dnsRecordMatchKey(in.Name, in.Type, in.Content)
		cur, ok := byKey[key]
		// Write decision after a match (D23): an explicit TTL (>=60) must match exactly; auto (0/1)
		// means "provider decides" and does not trigger an update; proxied is compared for cloudflare only
		needWrite := !ok
		if ok {
			if in.TTL >= 60 && cur.TTL != in.TTL {
				needWrite = true
			}
			if isCF && in.Proxied != cur.Proxied {
				needWrite = true
			}
		}
		if !needWrite {
			skipped++
			continue
		}
		if ok {
			rec, err := provider.UpdateRecord(r.Context(), zoneID, cur.ID, in)
			if err != nil {
				failed = append(failed, dnsImportFailed{Index: i, Name: in.Name, Error: err.Error()})
				continue
			}
			updated++
			byKey[key] = rec
			// M3 write linkage: the registry row follows after an update (failures only log, no rollback, D20)
			s.linkDNSRecordDomain("update", zoneID, rec)
		} else {
			rec, err := provider.CreateRecord(r.Context(), zoneID, in)
			if err != nil {
				failed = append(failed, dnsImportFailed{Index: i, Name: in.Name, Error: err.Error()})
				continue
			}
			created++
			// Duplicate entries within the same request: write back to the index, later ones skip (idempotent re-import, D23)
			byKey[key] = rec
			s.linkDNSRecordDomain("create", zoneID, rec)
		}
	}
	// Audit details contain counts only, no record contents (existing discipline: tokens/contents never enter the audit log)
	s.auditDNS(r, "dns_import", zoneID, "batch", map[string]int{
		"total": len(req.Records), "created": created, "updated": updated,
		"skipped": skipped, "failed": len(failed),
	})
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"total": len(req.Records), "created": created, "updated": updated,
		"skipped": skipped, "failed": failed,
	})
}

// handleDNSUpstreamError maps upstream errors uniformly to 502; input-validation errors to 400.
// Error messages come from the dns package (only the code/message returned by Cloudflare, no token)
func (s *Server) handleDNSUpstreamError(w http.ResponseWriter, r *http.Request, err error) {
	msg := err.Error()
	if strings.Contains(msg, "unsupported record type") ||
		strings.Contains(msg, "name and content are required") ||
		strings.Contains(msg, "ttl must be") ||
		strings.Contains(msg, "content must have") { // MX/SRV pack/unpack format errors (dnspod/alidns client)
		s.handleError(w, r, http.StatusBadRequest, msg)
		return
	}
	s.handleError(w, r, http.StatusBadGateway, msg)
}

// auditDNS audits DNS changes (resourceID = zoneID/record name; details contain no token)
func (s *Server) auditDNS(r *http.Request, action, zoneID, recordName string, details interface{}) {
	username := ""
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	s.audit.LogResource(username, action, audit.ResourceDNSRecord,
		fmt.Sprintf("%s/%s", zoneID, recordName),
		details, s.getClientIP(r), r.UserAgent())
}
