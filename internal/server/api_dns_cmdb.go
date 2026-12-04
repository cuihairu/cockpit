package server

// DNS management x Domain registry write linkage (dns-design.md M3, D18-D20).
// M1 only had read-only linkage (the in_cmdb annotation on the zones list); this file wires up the write path:
//   - zone-level explicit register/unregister: POST/DELETE /api/dns/zones/{zid}/cmdb
//   - after DNS records (A/AAAA/CNAME) CRUD succeeds, registry rows follow automatically
//
// Principle (D20): the provider side is the source of truth and must succeed first; registry linkage is best-effort -
// a linkage failure only logs, never rolls back the DNS operation or affects the API response; same-name rows declared
// by inventory or registered manually are never overwritten (unique index + pre-check as double insurance).

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/dns"
	"github.com/cuihairu/cockpit/internal/storage"
)

// dnsCMDBSourceLabel is the labels.source value for DNS-sourced registry rows (the basis for orphan detection)
const dnsCMDBSourceLabel = "dns"

// dnsCmdbRecordTypes lists the record types that participate in registry linkage: the three types that can "resolve to a domain name".
// The scope aligns with existing conventions (DDNS only writes A/AAAA; web proxied is A/AAAA/CNAME only);
// MX/TXT/NS/SRV/CAA are auxiliary data, not domain assets, and are not linked (D18, assumption noted).
var dnsCmdbRecordTypes = map[string]bool{"A": true, "AAAA": true, "CNAME": true}

// dnsZoneDomainID is the deterministic ID for zone-level registry rows; record-level appends -{rid}.
// Deterministic IDs (same as the acme-{id} precedent) let record delete/update locate the registry row without a reverse lookup.
func dnsZoneDomainID(zoneID string) string {
	return "dns-" + zoneID
}

func dnsRecordDomainID(zoneID, recordID string) string {
	return "dns-" + zoneID + "-" + recordID
}

// dnsRecordFQDN converts a record name to a fully-qualified domain. All three providers' ListRecords already
// normalize to full names at the client layer (D14: @ <-> zone name conversion); this is only a defensive fallback:
// empty name/@ is treated as the zone itself; bare subdomains without the zone suffix are completed; the trailing dot is stripped.
func dnsRecordFQDN(name, zoneName string) string {
	zoneName = strings.TrimSuffix(zoneName, ".")
	name = strings.TrimSuffix(strings.TrimSpace(name), ".")
	if name == "" || name == "@" || strings.EqualFold(name, zoneName) {
		return zoneName
	}
	if strings.HasSuffix(strings.ToLower(name), "."+strings.ToLower(zoneName)) {
		return name
	}
	return name + "." + zoneName
}

// dnsNormDomain normalizes a domain for registry comparison (same scope as the zones in_cmdb annotation)
func dnsNormDomain(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

// handleDNSZoneCMDB handles POST/DELETE /api/dns/zones/{zid}/cmdb - zone-level explicit
// registration/removal of Domain registry rows (D18)
func (s *Server) handleDNSZoneCMDB(w http.ResponseWriter, r *http.Request, zoneID string) {
	switch r.Method {
	case http.MethodPost:
		s.handleDNSZoneCMDBRegister(w, r, zoneID)
	case http.MethodDelete:
		s.handleDNSZoneCMDBUnregister(w, r, zoneID)
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleDNSZoneCMDBRegister registers a zone into the Domain registry. If a same-name row already exists (whether
// declared by inventory, registered manually, or a historical DNS source), it is always rejected with 409 - declared-state protection:
// the user must clean up the old row before registering, and the panel never silently overwrites someone else's row (D20).
func (s *Server) handleDNSZoneCMDBRegister(w http.ResponseWriter, r *http.Request, zoneID string) {
	provider := s.requireDNS(w, r)
	if provider == nil {
		return
	}
	zone, ok := s.dnsZoneByID(w, r, provider, zoneID)
	if !ok {
		return
	}
	if existing, err := s.db.GetDomainByName(zone.Name); err == nil && existing != nil {
		s.handleError(w, r, http.StatusConflict,
			fmt.Sprintf("domain %q already registered (id=%s); remove it first if it should be re-registered from DNS", zone.Name, existing.ID))
		return
	} else if err != nil && err != storage.ErrNotFound {
		s.handleError(w, r, http.StatusInternalServerError, "query domain registry failed")
		return
	}
	dom := &storage.Domain{
		ID:       dnsZoneDomainID(zoneID),
		Domain:   strings.TrimSuffix(zone.Name, "."),
		Provider: s.dnsProviderName(),
		Status:   "active",
		Labels:   map[string]string{"source": dnsCMDBSourceLabel, "zone_id": zoneID},
	}
	if err := s.db.UpsertDomain(dom); err != nil {
		log.Printf("[dns-cmdb] register zone %s failed: %v", zoneID, err)
		s.handleError(w, r, http.StatusInternalServerError, "register domain failed")
		return
	}
	s.auditDNSCMDB(r, "dns_cmdb_register", zoneID, dom.Domain)
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"registered": true, "id": dom.ID})
}

// handleDNSZoneCMDBUnregister removes a zone from the registry (D20): the zone row + all DNS-sourced record rows
// under that zone (labels.zone_id match) are cleared together - this is also the cleanup outlet for orphan rows
// (when the zone has already vanished from the provider, this endpoint does not query the provider and can still clean up).
// Only rows with labels.source == dns are deleted: when the ID matches but the source is not dns (e.g. inventory happens to
// declare a dns- prefixed ID), it is rejected with 409 to avoid mistakenly deleting declared state.
func (s *Server) handleDNSZoneCMDBUnregister(w http.ResponseWriter, r *http.Request, zoneID string) {
	provider := s.requireDNS(w, r)
	if provider == nil {
		return
	}
	id := dnsZoneDomainID(zoneID)
	// Single pass over the registry: locate the zone row + collect the zone's record rows (the registry row count is small;
	// same read pattern as the zones orphans reconciliation)
	domains, err := s.db.ListDomains()
	if err != nil {
		log.Printf("[dns-cmdb] unregister %s list failed: %v", zoneID, err)
		s.handleError(w, r, http.StatusInternalServerError, "query domain registry failed")
		return
	}
	var zoneRow *storage.Domain
	for _, d := range domains {
		if d.ID == id {
			zoneRow = d
		}
	}
	// The zone row may already be gone (orphan record rows left behind while the zone row was cleaned up first): as long as there are still
	// DNS-sourced rows under this zone, they are cleaned up as usual; only when neither exists is it truly unregistered
	if zoneRow != nil && zoneRow.Labels["source"] != dnsCMDBSourceLabel {
		s.handleError(w, r, http.StatusConflict,
			fmt.Sprintf("domain id=%s is not DNS-managed (source=%q); remove it in inventory instead", id, zoneRow.Labels["source"]))
		return
	}
	// Clear record-level follower rows before deleting the zone row: a mid-way failure returns 500 with the zone row kept, retryable
	removed := 0
	for _, d := range domains {
		if d.ID == id || d.Labels["source"] != dnsCMDBSourceLabel || d.Labels["zone_id"] != zoneID {
			continue
		}
		if err := s.db.DeleteDomain(d.ID); err != nil {
			log.Printf("[dns-cmdb] unregister %s sweep %s failed: %v", zoneID, d.ID, err)
			s.handleError(w, r, http.StatusInternalServerError, "unregister domain failed")
			return
		}
		removed++
	}
	if zoneRow != nil {
		if err := s.db.DeleteDomain(id); err != nil {
			log.Printf("[dns-cmdb] unregister %s failed: %v", id, err)
			s.handleError(w, r, http.StatusInternalServerError, "unregister domain failed")
			return
		}
	}
	if zoneRow == nil && removed == 0 {
		s.handleError(w, r, http.StatusNotFound, "domain not registered from this zone")
		return
	}
	domain := zoneID
	if zoneRow != nil {
		domain = zoneRow.Domain
	}
	s.auditDNSCMDB(r, "dns_cmdb_unregister", zoneID, domain)
	s.writeJSON(w, http.StatusOK, map[string]interface{}{"unregistered": zoneRow != nil, "records_removed": removed})
}

// dnsZoneByID pulls the full zone list from the provider to find the target (a non-hot path for linkage and registration;
// few zones; cloudflare pagination is encapsulated in the client). Returns 404 if not found.
func (s *Server) dnsZoneByID(w http.ResponseWriter, r *http.Request, provider dns.Provider, zoneID string) (dns.Zone, bool) {
	zones, err := provider.ListZones(r.Context())
	if err != nil {
		s.handleDNSUpstreamError(w, r, err)
		return dns.Zone{}, false
	}
	for _, z := range zones {
		if z.ID == zoneID {
			return z, true
		}
	}
	s.handleError(w, r, http.StatusNotFound, "zone not found on provider")
	return dns.Zone{}, false
}

// auditDNSCMDB audits registration/removal (linkage followers are not audited separately: dns_create/update/delete
// already leave a trace on the same action, avoiding duplication; see the todo assumption note)
func (s *Server) auditDNSCMDB(r *http.Request, action, zoneID, domainName string) {
	username := ""
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	s.audit.LogResource(username, action, audit.ResourceDomain,
		fmt.Sprintf("%s/%s", zoneID, domainName), nil, s.getClientIP(r), r.UserAgent())
}

// linkDNSRecordDomain is the registry follower (upsert) after record CRUD succeeds. action is used only for
// log attribution. Any step failure only logs - the DNS side already succeeded, the registry is best-effort (D20).
func (s *Server) linkDNSRecordDomain(action, zoneID string, rec *dns.Record) {
	if rec == nil || !dnsCmdbRecordTypes[rec.Type] {
		return
	}
	zone, ok := s.dnsZoneByNameID(zoneID)
	if !ok {
		log.Printf("[dns-cmdb] %s: skip linkage, zone %s not resolvable", action, zoneID)
		return
	}
	fqdn := dnsRecordFQDN(rec.Name, zone.Name)
	id := dnsRecordDomainID(zoneID, rec.ID)
	existing, err := s.db.GetDomainByName(fqdn)
	if err != nil && err != storage.ErrNotFound {
		log.Printf("[dns-cmdb] %s: query %s failed: %v", action, fqdn, err)
		return
	}
	if existing != nil && existing.ID != id {
		// A same-name row owned by an inventory declaration/manual registration/another record: do not overwrite (the unique index
		// is the final line of defense; the pre-check here leaves a readable log)
		log.Printf("[dns-cmdb] %s: skip, %s already owned by id=%s", action, fqdn, existing.ID)
		return
	}
	dom := &storage.Domain{
		ID:       id,
		Domain:   fqdn,
		Provider: s.dnsProviderName(),
		Status:   "active",
		Labels: map[string]string{
			"source":    dnsCMDBSourceLabel,
			"zone_id":   zoneID,
			"zone":      zone.Name,
			"record_id": rec.ID,
			"type":      rec.Type,
		},
	}
	if err := s.db.UpsertDomain(dom); err != nil {
		log.Printf("[dns-cmdb] %s: upsert %s (%s) failed: %v", action, id, fqdn, err)
	}
}

// unlinkDNSRecordDomain is the registry follower after a record is deleted (idempotent: a missing row is not an error).
// Failures only log (D20).
func (s *Server) unlinkDNSRecordDomain(zoneID, recordID string) {
	if err := s.db.DeleteDomain(dnsRecordDomainID(zoneID, recordID)); err != nil {
		log.Printf("[dns-cmdb] delete unlink %s failed: %v", dnsRecordDomainID(zoneID, recordID), err)
	}
}

// dnsZoneByNameID looks up a zone for record linkage (returns false when not found; the caller skips)
func (s *Server) dnsZoneByNameID(zoneID string) (dns.Zone, bool) {
	if s.dns == nil {
		return dns.Zone{}, false
	}
	zones, err := s.dns.ListZones(context.Background())
	if err != nil {
		return dns.Zone{}, false
	}
	for _, z := range zones {
		if z.ID == zoneID {
			return z, true
		}
	}
	return dns.Zone{}, false
}

// listDNSOrphans is the reverse reconciliation (D20): DNS-sourced rows in the registry whose zone is no longer in the current
// provider zone list (leftovers after a zone is deleted outside the panel / the provider is switched). Ownership determination
// scope: record-level rows use labels.zone (their own domain is a subdomain and must not be compared against zone names),
// zone-level rows use their own domain. Returns a summary list; the panel does not auto-delete - the user disposes of them
// via unregistering (DELETE clears all DNS-sourced rows of that zone together).
// dnsOrphan is an orphan row summary (a struct keeps the JSON key order stable, convenient for end-to-end assertions).
// zone_id lets the frontend clean up in a targeted way (orphan zones are not in the zone dropdown).
type dnsOrphan struct {
	ID     string `json:"id"`
	Domain string `json:"domain"`
	ZoneID string `json:"zone_id"`
}

func (s *Server) listDNSOrphans(zones []dns.Zone) []dnsOrphan {
	zoneNames := make(map[string]bool, len(zones))
	for _, z := range zones {
		zoneNames[dnsNormDomain(z.Name)] = true
	}
	domains, err := s.db.ListDomains()
	if err != nil {
		return nil
	}
	orphans := []dnsOrphan{}
	for _, d := range domains {
		if d.Labels["source"] != dnsCMDBSourceLabel {
			continue
		}
		owner := d.Domain
		if z, ok := d.Labels["zone"]; ok && z != "" {
			owner = z
		}
		if zoneNames[dnsNormDomain(owner)] {
			continue
		}
		orphans = append(orphans, dnsOrphan{ID: d.ID, Domain: d.Domain, ZoneID: d.Labels["zone_id"]})
	}
	return orphans
}
