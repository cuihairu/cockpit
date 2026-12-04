package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/overlay"
	"github.com/cuihairu/cockpit/internal/protocol"
)

// Overlay cloud management API (see docs/guide/overlay-design.md M2, D11-D19).
// The server connects directly to the ZeroTier Central / Tailscale control planes; the agent is not involved;
// cloud members/devices are matched against agent-reported identities in the registry to produce the managed flag (D17/D18).
//
//	GET    /api/overlay/cloud                                          list + cross-check (browsing, not audited)
//	POST   /api/overlay/cloud/zerotier/networks/{nwid}/members/{mid}   authorize/revoke (audited as overlay_authz)
//	DELETE /api/overlay/cloud/zerotier/networks/{nwid}/members/{mid}   remove (audited as overlay_remove)
//	POST   /api/overlay/cloud/tailscale/devices/{devid}/authorize      authorize (audited as overlay_authz)
//	DELETE /api/overlay/cloud/tailscale/devices/{devid}                remove (audited as overlay_remove)

// D19 ID whitelist (the cloud API makes outbound calls; without validation IDs would be injected as request paths)
var (
	ztNetworkIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)
	ztMemberIDRe  = regexp.MustCompile(`^[0-9a-f]{10}$`)
	tsDeviceIDRe  = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// overlayCloudMemberOut / device rows = cloud client whitelisted structs + managed flag
type overlayCloudMemberOut struct {
	overlay.ZeroTierMember
	Managed bool `json:"managed"`
}

type overlayCloudDeviceOut struct {
	overlay.TailscaleDevice
	Managed bool `json:"managed"`
}

// handleOverlayCloud dispatches /api/overlay/cloud and its subpaths
func (s *Server) handleOverlayCloud(w http.ResponseWriter, r *http.Request) {
	sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/overlay/cloud"), "/")
	switch {
	case sub == "":
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleOverlayCloudList(w, r)
	case strings.HasPrefix(sub, "zerotier/networks/"):
		s.handleOverlayZTMember(w, r, strings.TrimPrefix(sub, "zerotier/networks/"))
	case strings.HasPrefix(sub, "tailscale/devices/"):
		s.handleOverlayTSDevice(w, r, strings.TrimPrefix(sub, "tailscale/devices/"))
	default:
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
	}
}

// handleOverlayCloudList GET /api/overlay/cloud — both providers fetched in one pass; an
// unconfigured segment reports configured:false, and a single provider's failure degrades instead of a wholesale 5xx (D13)
func (s *Server) handleOverlayCloudList(w http.ResponseWriter, r *http.Request) {
	ztIDs, tsIDs := s.overlayIdentitySets()

	resp := map[string]interface{}{}
	if s.overlayZT == nil {
		resp["zerotier"] = map[string]interface{}{"configured": false}
	} else {
		seg := map[string]interface{}{"configured": true, "error": ""}
		networks, err := s.overlayZT.Networks(r.Context())
		if err != nil {
			seg["error"] = overlayCloudErrSummary(err)
			networks = nil
		}
		out := make([]map[string]interface{}, 0, len(networks))
		for _, n := range networks {
			members := make([]overlayCloudMemberOut, 0, len(n.Members))
			for _, m := range n.Members {
				members = append(members, overlayCloudMemberOut{ZeroTierMember: m, Managed: ztIDs[m.ID]})
			}
			out = append(out, map[string]interface{}{
				"id": n.ID, "name": n.Name, "members": members,
			})
		}
		seg["networks"] = out
		resp["zerotier"] = seg
	}

	if s.overlayTS == nil {
		resp["tailscale"] = map[string]interface{}{"configured": false}
	} else {
		seg := map[string]interface{}{"configured": true, "error": "", "tailnet": s.overlayTS.TailnetName()}
		devices, err := s.overlayTS.Devices(r.Context())
		if err != nil {
			seg["error"] = overlayCloudErrSummary(err)
			devices = nil
		}
		out := make([]overlayCloudDeviceOut, 0, len(devices))
		for _, d := range devices {
			out = append(out, overlayCloudDeviceOut{TailscaleDevice: d, Managed: tsIDs[d.ID]})
		}
		seg["devices"] = out
		resp["tailscale"] = seg
	}

	s.writeJSON(w, http.StatusOK, resp)
}

// handleOverlayZTMember /zerotier/networks/{nwid}/members/{mid}
func (s *Server) handleOverlayZTMember(w http.ResponseWriter, r *http.Request, sub string) {
	// sub shape: {nwid}/members/{mid}
	parts := strings.Split(strings.Trim(sub, "/"), "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] != "members" || parts[2] == "" {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	networkID, memberID := parts[0], parts[2]
	if !ztNetworkIDRe.MatchString(networkID) {
		s.handleError(w, r, http.StatusBadRequest, "invalid zerotier network id")
		return
	}
	if !ztMemberIDRe.MatchString(memberID) {
		s.handleError(w, r, http.StatusBadRequest, "invalid zerotier member id")
		return
	}
	if s.overlayZT == nil {
		s.overlayCloudNotConfigured(w, r, "zerotier")
		return
	}

	switch r.Method {
	case http.MethodPost:
		var body struct {
			Authorized *bool `json:"authorized"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil || body.Authorized == nil {
			s.handleError(w, r, http.StatusBadRequest, "body must be {\"authorized\": true|false}")
			return
		}
		if err := s.overlayZT.SetMemberAuthorized(r.Context(), networkID, memberID, *body.Authorized); err != nil {
			s.handleOverlayCloudUpstream(w, r, err)
			return
		}
		s.auditOverlayCloud(r, "overlay_authz",
			fmt.Sprintf("zerotier/%s/%s", networkID, memberID),
			map[string]interface{}{"provider": "zerotier", "authorized": *body.Authorized})
		s.writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
	case http.MethodDelete:
		if err := s.overlayZT.DeleteMember(r.Context(), networkID, memberID); err != nil {
			s.handleOverlayCloudUpstream(w, r, err)
			return
		}
		s.auditOverlayCloud(r, "overlay_remove",
			fmt.Sprintf("zerotier/%s/%s", networkID, memberID),
			map[string]interface{}{"provider": "zerotier"})
		s.writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleOverlayTSDevice /tailscale/devices/{devid}[/authorize]
func (s *Server) handleOverlayTSDevice(w http.ResponseWriter, r *http.Request, sub string) {
	parts := strings.Split(strings.Trim(sub, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	deviceID := parts[0]
	authorize := len(parts) == 2 && parts[1] == "authorize"
	if len(parts) > 2 || (len(parts) == 2 && !authorize) {
		s.handleError(w, r, http.StatusNotFound, "API endpoint not found")
		return
	}
	if !tsDeviceIDRe.MatchString(deviceID) {
		s.handleError(w, r, http.StatusBadRequest, "invalid tailscale device id")
		return
	}
	if s.overlayTS == nil {
		s.overlayCloudNotConfigured(w, r, "tailscale")
		return
	}

	switch {
	case r.Method == http.MethodPost && authorize:
		if err := s.overlayTS.AuthorizeDevice(r.Context(), deviceID); err != nil {
			s.handleOverlayCloudUpstream(w, r, err)
			return
		}
		s.auditOverlayCloud(r, "overlay_authz", "tailscale/"+deviceID,
			map[string]interface{}{"provider": "tailscale", "authorized": true})
		s.writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
	case r.Method == http.MethodDelete && !authorize:
		if err := s.overlayTS.DeleteDevice(r.Context(), deviceID); err != nil {
			s.handleOverlayCloudUpstream(w, r, err)
			return
		}
		s.auditOverlayCloud(r, "overlay_remove", "tailscale/"+deviceID,
			map[string]interface{}{"provider": "tailscale"})
		s.writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// overlayIdentitySets collects overlay network identities from the overlay capability metadata
// of every agent in the registry, to serve as CMDB cross-check match keys (D17/D18). The metadata comes
// from JSON deserialization, with defensive assertions at each level; any shape mismatch is ignored.
func (s *Server) overlayIdentitySets() (ztNodeIDs, tsDeviceIDs map[string]bool) {
	ztNodeIDs = map[string]bool{}
	tsDeviceIDs = map[string]bool{}
	if s.registry == nil {
		return ztNodeIDs, tsDeviceIDs
	}
	for _, agent := range s.registry.List() {
		nodeID, deviceID := overlayIdentityFromCapabilities(agent.GetCapabilities())
		if nodeID != "" {
			ztNodeIDs[nodeID] = true
		}
		if deviceID != "" {
			tsDeviceIDs[deviceID] = true
		}
	}
	return ztNodeIDs, tsDeviceIDs
}

// overlayIdentityFromCapabilities extracts a single agent's zerotier nodeId and
// tailscale device id (D15 identity structure; missing/malformed returns empty strings)
func overlayIdentityFromCapabilities(caps []protocol.Capability) (nodeID, deviceID string) {
	for _, c := range caps {
		if c.Type != "overlay" {
			continue
		}
		identity, ok := c.Metadata["identity"].(map[string]interface{})
		if !ok {
			continue
		}
		if zt, ok := identity["zerotier"].(map[string]interface{}); ok {
			nodeID, _ = zt["nodeId"].(string)
		}
		if ts, ok := identity["tailscale"].(map[string]interface{}); ok {
			deviceID, _ = ts["id"].(string)
		}
	}
	return nodeID, deviceID
}

// overlayCloudNotConfigured mutation ops get a uniform 503 + guidance when the provider is
// unconfigured (names the missing key, never the credential value, D12)
func (s *Server) overlayCloudNotConfigured(w http.ResponseWriter, r *http.Request, provider string) {
	var msg string
	if provider == "zerotier" {
		msg = "Overlay cloud management not configured: set overlay.zerotier.api_token in config.yaml or ZEROTIER_API_TOKEN env"
	} else {
		msg = "Overlay cloud management not configured: set overlay.tailscale.api_token in config.yaml or TAILSCALE_API_TOKEN env"
	}
	s.handleError(w, r, http.StatusServiceUnavailable, msg)
}

// overlayCloudErrSummary display summary of a cloud error (UpstreamError already truncates the body,
// and the token lives in request headers so it is never echoed, D12)
func overlayCloudErrSummary(err error) string {
	return err.Error()
}

// handleOverlayCloudUpstream maps cloud errors to gateway errors (same 502 convention as DNS),
// and the summary carries no request context
func (s *Server) handleOverlayCloudUpstream(w http.ResponseWriter, r *http.Request, err error) {
	s.handleError(w, r, http.StatusBadGateway, overlayCloudErrSummary(err))
}

// auditOverlayCloud audit of cloud management mutations (D14; details record only booleans/names, never tokens)
func (s *Server) auditOverlayCloud(r *http.Request, action, resourceID string, details interface{}) {
	username := ""
	if userInfo, ok := auth.GetUserFromContext(r); ok {
		username = userInfo.Username
	}
	s.audit.LogResource(username, action, audit.ResourceOverlayMember,
		resourceID, details, s.getClientIP(r), r.UserAgent())
}
