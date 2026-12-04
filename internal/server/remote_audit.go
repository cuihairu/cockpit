package server

import (
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/config"
)

// validateRemoteTarget checks whether the target host is allowed for remote-control connections.
//
// Rules (short-circuit in order):
//  1. Config explicitly enables AllowArbitraryTarget -> allow all
//  2. host matches an explicit host/IP or CIDR in the AllowedTargets list (port unrestricted) -> allow
//  3. Otherwise deny
//
// Return values:
//   - allow=true means it passes; allow=false means it is denied, with errMsg giving a client-displayable reason
func (s *Server) validateRemoteTarget(host string) (allow bool, errMsg string) {
	if host == "" {
		return false, "missing target host"
	}

	cfg := s.remoteControlConfig()
	if cfg != nil && cfg.AllowArbitraryTarget {
		return true, ""
	}

	host = strings.TrimSpace(host)
	allowed := s.collectAllowedTargets()
	for _, a := range allowed {
		if targetMatchesAllowEntry(host, a) {
			return true, ""
		}
	}
	return false, fmt.Sprintf("target host %q is not allowed; add it to remote_control.allowed_targets (host/IP/CIDR) or enable remote_control.allow_arbitrary_target", host)
}

func (s *Server) validateRemoteTargetForAgent(agentID, host string, port int) (allow bool, errMsg string) {
	match, errMsg := s.matchRemoteEgress(agentID, host, port)
	return match != nil, errMsg
}

func targetMatchesAllowEntry(host, entry string) bool {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return false
	}

	if entry == host {
		return true
	}

	_, network, err := net.ParseCIDR(entry)
	if err != nil {
		return false
	}

	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}

	return network.Contains(ip)
}

// remoteControlConfig reads the remote-control config safely (tolerates nil)
func (s *Server) remoteControlConfig() *remoteControlConfigView {
	if s.cfg == nil || s.cfg.RemoteControl == nil {
		return nil
	}
	return &remoteControlConfigView{
		AllowArbitraryTarget: s.cfg.RemoteControl.AllowArbitraryTarget,
		AllowedTargets:       s.cfg.RemoteControl.AllowedTargets,
		EgressPolicies:       buildRemoteEgressPolicyViews(s.cfg.RemoteControl.EgressPolicies),
	}
}

// remoteControlConfigView internal read-only view, avoiding direct exposure of *config.RemoteControlConfig
type remoteControlConfigView struct {
	AllowArbitraryTarget bool
	AllowedTargets       []string
	EgressPolicies       []*remoteEgressPolicyView
}

type remoteEgressPolicyView struct {
	AgentID        string
	AllowedTargets []string
	AllowedPorts   map[int]struct{}
}

type remoteEgressMatch struct {
	Mode    string
	AgentID string
	Port    int
}

// collectAllowedTargets aggregates the configured allowlist
func (s *Server) collectAllowedTargets() []string {
	cfg := s.remoteControlConfig()
	if cfg == nil {
		return nil
	}
	return cfg.AllowedTargets
}

func (s *Server) matchRemoteEgress(agentID, host string, port int) (*remoteEgressMatch, string) {
	if allow, errMsg := s.validateRemoteTarget(host); !allow {
		return nil, errMsg
	}

	cfg := s.remoteControlConfig()
	if cfg == nil || len(cfg.EgressPolicies) == 0 {
		return &remoteEgressMatch{Mode: "global-allow-list"}, ""
	}

	// Multi-policy hit rule (D-2026-10-12-2): multiple egress policies for the same agent are merged with
	// the judgment "any policy that allows both the target and the port allows the connection", independent of config order;
	// no cross-policy stitching (policy A's target x policy B's port does not constitute an allow).
	targetAllowed := false
	agentListed := false
	for _, policy := range cfg.EgressPolicies {
		if policy == nil || strings.TrimSpace(policy.AgentID) != strings.TrimSpace(agentID) {
			continue
		}
		agentListed = true
		if !policy.allowsTarget(host) {
			continue
		}
		targetAllowed = true
		if policy.allowsPort(port) {
			return &remoteEgressMatch{
				Mode:    "agent-egress",
				AgentID: policy.AgentID,
				Port:    port,
			}, ""
		}
	}

	if !agentListed {
		return nil, fmt.Sprintf("agent %q is not allowed for remote egress; add it to remote_control.egress", agentID)
	}
	if !targetAllowed {
		return nil, fmt.Sprintf("target host %q is not allowed for agent %q; add it to remote_control.egress[].allowed_targets", strings.TrimSpace(host), agentID)
	}
	return nil, fmt.Sprintf("target port %d is not allowed for agent %q; add it to remote_control.egress[].allowed_ports", port, agentID)
}

func buildRemoteEgressPolicyViews(policies []*config.RemoteEgressPolicy) []*remoteEgressPolicyView {
	if len(policies) == 0 {
		return nil
	}

	result := make([]*remoteEgressPolicyView, 0, len(policies))
	for _, policy := range policies {
		if policy == nil {
			continue
		}
		view := &remoteEgressPolicyView{
			AgentID:        strings.TrimSpace(policy.AgentID),
			AllowedTargets: policy.AllowedTargets,
			AllowedPorts:   make(map[int]struct{}, len(policy.AllowedPorts)),
		}
		for _, port := range policy.AllowedPorts {
			if port > 0 {
				view.AllowedPorts[port] = struct{}{}
			}
		}
		result = append(result, view)
	}
	return result
}

func (p *remoteEgressPolicyView) allowsTarget(host string) bool {
	if p == nil || len(p.AllowedTargets) == 0 {
		return false
	}
	for _, allowed := range p.AllowedTargets {
		if targetMatchesAllowEntry(host, allowed) {
			return true
		}
	}
	return false
}

func (p *remoteEgressPolicyView) allowsPort(port int) bool {
	if p == nil || port <= 0 || len(p.AllowedPorts) == 0 {
		return false
	}
	_, ok := p.AllowedPorts[port]
	return ok
}

func (m *remoteEgressMatch) summary() string {
	if m == nil {
		return ""
	}
	if m.Mode == "global-allow-list" {
		return "global-allow-list"
	}
	if m.Mode == "agent-egress" {
		return fmt.Sprintf("agent:%s port:%d", m.AgentID, m.Port)
	}
	return ""
}

// auditRemoteStart writes the audit log for the start of a remote-control session
func (s *Server) auditRemoteStart(action, userID, username, ip, userAgent string, details *audit.RemoteSessionDetails) {
	if s.audit == nil || details == nil {
		return
	}
	if err := s.audit.LogRemoteSession(action, userID, username, audit.StatusSuccess, ip, userAgent, details); err != nil {
		fmt.Printf("audit remote start failed: %v\n", err)
	}
}

func (s *Server) auditRemoteFailure(userID, username, ip, userAgent string, details *audit.RemoteSessionDetails) {
	if s.audit == nil || details == nil {
		return
	}
	if err := s.audit.LogRemoteSession(audit.ActionRemoteStart, userID, username, audit.StatusFailure, ip, userAgent, details); err != nil {
		fmt.Printf("audit remote failure failed: %v\n", err)
	}
}

// auditRemoteEnd writes the audit log for the end of a remote-control session
func (s *Server) auditRemoteEnd(userID, username, ip, userAgent string, details *audit.RemoteSessionDetails) {
	if s.audit == nil || details == nil {
		return
	}
	if err := s.audit.LogRemoteSession(audit.ActionRemoteEnd, userID, username, audit.StatusSuccess, ip, userAgent, details); err != nil {
		fmt.Printf("audit remote end failed: %v\n", err)
	}
}

// rejectTargetDenied builds the "target not authorized" HTTP response uniformly
func rejectTargetDenied(w http.ResponseWriter, reason string) {
	http.Error(w, reason, http.StatusForbidden)
}
