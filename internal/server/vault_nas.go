package server

import (
	"log"
	"strings"
	"time"
)

// nasVaultPrefix vault entry prefix: nas/<name> (vault-design.md V6 first wave 2)
const nasVaultPrefix = "nas/"

// vaultNasTargets reads vault nas/ entries and assembles the agent push shape (the same
// shape as COCKPIT_NAS_TARGETS JSON, rpc.NasTarget). If the vault provider is not configured
// it returns false (callers distinguish "no vault" from "vault empty"); a single read failure degrades by skipping.
// Plaintext only flows in-memory in the return value, never logged.
func (s *Server) vaultNasTargets() ([]map[string]interface{}, bool) {
	if s.vaultProvider == nil {
		return nil, false
	}
	metas, err := s.vaultProvider.List(nasVaultPrefix)
	if err != nil {
		return nil, true
	}
	targets := make([]map[string]interface{}, 0, len(metas))
	for _, m := range metas {
		e, err := s.vaultProvider.Read(m.Path)
		if err != nil {
			log.Printf("vault: read %s failed for nas targets", m.Path)
			continue
		}
		t := map[string]interface{}{
			"name":     strings.TrimPrefix(e.Path, nasVaultPrefix),
			"type":     e.Meta["type"],
			"addr":     e.Meta["addr"],
			"username": e.Username,
			"password": e.Value,
		}
		if e.Meta["insecure_tls"] == "true" {
			t["insecureTls"] = true
		}
		targets = append(targets, t)
	}
	return targets, true
}

// pushNasTargets pushes vault nas/ entries to a single agent (nas.set_targets RPC).
// When the agent has not registered the nas provider the RPC errors and degrades to false (capability guidance goes through the registration response).
func (s *Server) pushNasTargets(agentID string) bool {
	targets, hasVault := s.vaultNasTargets()
	if !hasVault || len(targets) == 0 {
		return false
	}
	if _, err := s.CallAgent(agentID, "nas.set_targets", map[string]interface{}{"targets": targets}); err != nil {
		return false
	}
	return true
}

// pushNasTargetsAll re-pushes to all online agents after an entry change (fire-and-forget;
// offline agents get the latest targets via the registration response on next registration).
func (s *Server) pushNasTargetsAll() {
	for _, a := range s.registry.List() {
		s.pushNasTargets(a.ID)
	}
}

// registerRespPayload assembles the registration response payload; when the vault has nas/ entries it delivers
// NAS target guidance with the response (vault-design.md V6), and marks the agent connection object (included in reconciliation).
func (s *Server) registerRespPayload(agent *Agent) map[string]interface{} {
	payload := map[string]interface{}{
		"status":            "accepted",
		"serverTime":        time.Now().Unix(),
		"heartbeatInterval": int(30),
	}
	targets, hasVault := s.vaultNasTargets()
	if hasVault && len(targets) > 0 {
		payload["nasTargets"] = targets
		agent.nasVaultTargets = true
	}
	return payload
}

// nasScanAgents NAS reconciliation targets: agents that declare the nas capability or received vault target guidance.
func (s *Server) nasScanAgents() []*Agent {
	var agents []*Agent
	for _, a := range s.registry.List() {
		if a.NasObservationReady() {
			agents = append(agents, a)
		}
	}
	return agents
}
