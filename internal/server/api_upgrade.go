package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Agent upgrade and rollback API (P0 Agent fourth slice, see docs/design/agent-upgrade-rollback.md).
// Boundary (design §2): **no bulk upgrades** — the upgrade API only accepts an explicitly specified single agent;
// OS-level replacement of the agent binary requires real-machine acceptance (honestly deferred, this slice only lands the control plane).

// handleUpgradeAPI dispatches the /upgrade surface:
//
//	GET  /upgrade             upgrade intent list (?agentId= filter)
//	GET  /upgrade/{id}        single intent (final state and reason, for troubleshooting)
//	GET  /upgrade/artifacts   artifact registry list
//	POST /upgrade/artifacts   upload artifact (multipart: file + version/arch/os/min_version)
func (s *Server) handleUpgradeAPI(w http.ResponseWriter, r *http.Request, path string) {
	rest := strings.TrimPrefix(path, "/upgrade")
	rest = strings.TrimPrefix(rest, "/")

	switch {
	case rest == "":
		s.handleUpgradeList(w, r)
	case rest == "artifacts":
		if r.Method == http.MethodPost {
			s.handleArtifactUpload(w, r)
			return
		}
		if r.Method != http.MethodGet {
			s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		arts, err := s.db.ListArtifacts()
		if err != nil {
			s.handleError(w, r, http.StatusInternalServerError, "failed to list artifacts")
			return
		}
		if arts == nil {
			arts = []storage.AgentArtifact{}
		}
		s.writeJSON(w, http.StatusOK, arts)
	case rest != "":
		s.handleUpgradeGet(w, r, rest)
	}
}

// handleUpgradeList upgrade intent list (empty agentId = all).
func (s *Server) handleUpgradeList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	intents, err := s.db.ListUpgrades(r.URL.Query().Get("agentId"), 0)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to list upgrades")
		return
	}
	if intents == nil {
		intents = []storage.AgentUpgrade{}
	}
	s.writeJSON(w, http.StatusOK, intents)
}

// handleUpgradeGet single upgrade intent.
func (s *Server) handleUpgradeGet(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	u, err := s.db.GetUpgrade(id)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to load upgrade intent")
		return
	}
	if u == nil {
		s.handleError(w, r, http.StatusNotFound, "upgrade intent not found")
		return
	}
	s.writeJSON(w, http.StatusOK, u)
}

// handleArtifactUpload uploads an upgrade artifact (multipart). sha256 is computed by the server over the content,
// client-declared hashes are not accepted (verifies artifact content consistency, see design §3.1).
func (s *Server) handleArtifactUpload(w http.ResponseWriter, r *http.Request) {
	username := requestUsername(r)
	max := s.upgradeMaxArtifactBytes()
	if err := r.ParseMultipartForm(max + (1 << 20)); err != nil {
		s.handleError(w, r, http.StatusRequestEntityTooLarge, "artifact exceeds size limit")
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		s.handleError(w, r, http.StatusBadRequest, "multipart field 'file' is required")
		return
	}
	defer file.Close()

	version := strings.TrimSpace(r.FormValue("version"))
	arch := strings.TrimSpace(r.FormValue("arch"))
	osName := strings.TrimSpace(r.FormValue("os"))
	minVersion := strings.TrimSpace(r.FormValue("min_version"))

	h := sha256.New()
	n, err := io.Copy(h, file)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to read artifact")
		return
	}
	shasum := hex.EncodeToString(h.Sum(nil))
	if max > 0 && n > max {
		s.handleError(w, r, http.StatusRequestEntityTooLarge,
			"artifact exceeds size limit")
		return
	}
	if err := validateArtifactMeta(version, minVersion, shasum, n, max); err != nil {
		s.handleError(w, r, http.StatusBadRequest, err.Error())
		return
	}

	// Same version+arch+os is an overwrite update (idempotent): an existing registration keeps its original id, otherwise a new id is issued
	id := protocol.GenerateID()
	now := time.Now()
	art := &storage.AgentArtifact{
		ID: id, Version: version, Arch: arch, OS: osName,
		Size: n, SHA256: shasum, MinVersion: minVersion,
		CreatedAt: now, UpdatedAt: now,
	}
	if existing, err := s.db.GetArtifact(version, arch, osName); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to load artifact")
		return
	} else if existing != nil {
		art.ID = existing.ID
		art.CreatedAt = existing.CreatedAt
	}
	if err := s.db.SaveArtifact(art); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to store artifact")
		return
	}
	s.audit.LogResource(username, audit.ActionAgentArtifact, audit.ResourceAgentArtifact,
		art.ID, map[string]interface{}{
			"version": version, "arch": arch, "os": osName,
			"size": n, "sha256": shasum, "minVersion": minVersion,
		}, s.getClientIP(r), r.UserAgent())
	s.writeJSON(w, http.StatusCreated, art)
}

// handleAgentUpgrade single-agent explicit upgrade intent (POST /agents/{id}/upgrade,
// see design §3.2). Non-bulk: only accepts a single agent, no "all" switch.
func (s *Server) handleAgentUpgrade(w http.ResponseWriter, r *http.Request, agentID string) {
	if r.Method != http.MethodPost {
		s.handleError(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Version              string   `json:"version"`
		Arch                 string   `json:"arch"`
		OS                   string   `json:"os"`
		RequiredCapabilities []string `json:"requiredCapabilities"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "invalid request body")
		return
	}
	body.Version = strings.TrimSpace(body.Version)
	if body.Version == "" {
		s.handleError(w, r, http.StatusBadRequest, "version is required")
		return
	}

	agent, err := s.db.GetAgent(agentID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			s.handleError(w, r, http.StatusNotFound, "agent not found")
			return
		}
		s.handleError(w, r, http.StatusInternalServerError, "failed to load agent")
		return
	}
	if !s.agentOnline(agent) {
		s.handleError(w, r, http.StatusConflict, "agent is not online")
		return
	}
	// Only upgrades allowed (downgrades and same-version re-upgrades are rejected); version comparison uses semver-lite —
	// before artifact resolution: a downgrade request does not turn into 503 merely because "the downgrade artifact happens to be unregistered"
	if protocol.CompareVersion(body.Version, agent.Version) <= 0 {
		s.handleError(w, r, http.StatusConflict, fmt.Sprintf(
			"upgrade requires a higher version (agent %q, target %q)", agent.Version, body.Version))
		return
	}
	// The target artifact must be registered (design §3.1); missing arch/os = any registered platform
	art, err := s.resolveArtifact(body.Version, body.Arch, body.OS)
	if err != nil {
		s.handleError(w, r, http.StatusServiceUnavailable, err.Error())
		return
	}
	// Minimum upgrade starting point declared by the artifact (§3.1 min_version gating; empty = no limit)
	if !protocol.VersionSatisfies(agent.Version, art.MinVersion) {
		s.handleError(w, r, http.StatusConflict, fmt.Sprintf(
			"agent %q below artifact min_version %q", agent.Version, art.MinVersion))
		return
	}

	now := time.Now()
	intent := &storage.AgentUpgrade{
		ID:           protocol.GenerateID(),
		AgentID:      agentID,
		FromVersion:  agent.Version,
		ToVersion:    body.Version,
		ArtifactID:   art.ID,
		Status:       storage.UpgradeStatusPlanned,
		Operator:     requestUsername(r),
		RequiredCaps: body.RequiredCapabilities,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := s.db.CreateUpgrade(intent); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "failed to create upgrade intent")
		return
	}
	s.audit.LogResource(intent.Operator, audit.ActionAgentUpgrade, audit.ResourceAgentUpgrade,
		intent.ID, map[string]interface{}{
			"agentId": agentID, "fromVersion": intent.FromVersion,
			"toVersion": intent.ToVersion, "artifactId": art.ID,
			"status": intent.Status,
		}, s.getClientIP(r), r.UserAgent())
	s.writeJSON(w, http.StatusCreated, intent)
}

// resolveArtifact resolves the target artifact: explicit arch/os matches exactly, default matches any platform.
func (s *Server) resolveArtifact(version, arch, osName string) (*storage.AgentArtifact, error) {
	if arch != "" || osName != "" {
		art, err := s.db.GetArtifact(version, arch, osName)
		if err != nil {
			return nil, fmt.Errorf("failed to load artifact: %w", err)
		}
		if art == nil {
			return nil, fmt.Errorf("no artifact registered for version %s (arch %q, os %q)", version, arch, osName)
		}
		return art, nil
	}
	arts, err := s.db.ListArtifacts()
	if err != nil {
		return nil, fmt.Errorf("failed to load artifacts: %w", err)
	}
	for _, a := range arts {
		if a.Version == version {
			return &a, nil
		}
	}
	return nil, fmt.Errorf("no artifact registered for version %s", version)
}

// agentOnline whether the agent is online (the DB row's status is authoritative).
func (s *Server) agentOnline(agent *storage.Agent) bool {
	return agent != nil && agent.Status == "online"
}

// requestUsername gets the logged-in user ("unknown" when there is no context).
func requestUsername(r *http.Request) string {
	if u, ok := auth.GetUserFromContext(r); ok && u.Username != "" {
		return u.Username
	}
	return "unknown"
}
