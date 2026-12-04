package server

import (
	"errors"
	"log"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Upgrade intent state machine reconciliation (P0 Agent fourth slice, see docs/design/agent-upgrade-rollback.md
// §3.2/§3.3). Status advancement is driven by server reconciliation, not by frontend polling writing state.
// Boundary: the control plane only observes agent-reported version/capabilities and advances the intent; OS-level
// replacement of the agent binary requires real-machine acceptance (honestly deferred, this slice does not ship packages).

// upgradeReconcileInterval reconciliation interval (package-level variable only so tests can inject).
var upgradeReconcileInterval = 5 * time.Second

// upgradeReconcileLoop reconciliation loop: advances all non-terminal upgrade intents.
func (s *Server) upgradeReconcileLoop() {
	ticker := time.NewTicker(upgradeReconcileInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.reconcileUpgrades()
		}
	}
}

// reconcileUpgrades advances all non-terminal intents (single round; a failure does not interrupt the rest).
func (s *Server) reconcileUpgrades() {
	intents, err := s.db.ListActiveUpgrades()
	if err != nil {
		log.Printf("upgrade reconcile: list active failed: %v", err)
		return
	}
	for i := range intents {
		s.advanceUpgrade(&intents[i])
	}
}

// advanceUpgrade advances a single intent: reads the agent's current version/capabilities, decides the next status via the pure
// upgradeNextStatus function, advances with a conditional UPDATE and audits.
func (s *Server) advanceUpgrade(u *storage.AgentUpgrade) {
	agent, err := s.db.GetAgent(u.AgentID)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		log.Printf("upgrade reconcile: agent %s load failed: %v", u.AgentID, err)
		return
	}
	agentVersion := ""
	capOK := upgradeCapabilityOK(nil, u.RequiredCaps)
	if agent != nil {
		agentVersion = agent.Version
		capOK = upgradeCapabilityOK(agent.Capabilities, u.RequiredCaps)
	}

	now := time.Now()
	next, reason := upgradeNextStatus(u, agentVersion, s.upgradeHealthWindow(), now, capOK)
	if next == "" {
		return // keep current state, wait for next round
	}
	hit, err := s.db.AdvanceUpgrade(u.ID, u.Status, next, reason, now)
	if err != nil {
		log.Printf("upgrade reconcile: advance %s failed: %v", u.ID, err)
		return
	}
	if hit == 0 {
		return // already advanced concurrently (another loop/test injection), abandon this round
	}
	s.audit.LogResource("cockpit-agent", audit.ActionAgentUpgrade, audit.ResourceAgentUpgrade,
		u.ID, map[string]interface{}{
			"agentId": u.AgentID, "from": u.Status, "to": next,
			"reason": reason, "agentVersion": agentVersion,
		}, "", "")
}
