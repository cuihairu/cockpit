package server

import (
	"net/http"
)

// handleInventoryConsistency GET /api/inventory/consistency (drift-design.md
// M6 D28/D30): comparing inventory declarations against what the agent actually reports -- an on-demand read model. Browse-type operations are not audited
// (same standard as drift check); when inventory sync is disabled, 503 with a pointed message.
func (s *Server) handleInventoryConsistency(w http.ResponseWriter, r *http.Request) {
	if s.inventorySync == nil {
		s.handleError(w, r, http.StatusServiceUnavailable,
			"inventory sync 未启用：在 config.yaml 设置 inventory.path 指向 inventory YAML 后重启")
		return
	}
	report, err := s.inventorySync.Consistency()
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	s.writeJSON(w, http.StatusOK, report)
}
