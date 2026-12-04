package server

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/storage"
)

// Remote-control credential vault (Alibaba Cloud Workbench password-vault mode, 2026-10-02):
// credentials are AES-GCM encrypted and persisted (storage.RemoteCredential); plaintext is decrypted only at connection injection
// (the use_saved path of handleTicketCreate) and never sent back to the browser. Management operations
// (save/delete) require second-factor verification — re-entering the login password or a TOTP code; on success a short-lived,
// multi-use vault token is issued; connecting with a saved credential itself only needs the login session (that is the convenience point).

// vaultTokenTTL vault token validity: 10 minutes of continuous management without repeated re-verification
const vaultTokenTTL = 10 * time.Minute

// vaultTokenEntry a single issued vault token
type vaultTokenEntry struct {
	userID    string
	expiresAt time.Time
}

// vaultTokens package-level token storage (same convention as terminalSessions/guacRelayReg:
// no dependence on Server fields, tests can use a zero-value Server and go through the real dispatch path). Expired entries are
// lazily cleaned at issue/verify time; no resident goroutine is started.
var (
	vaultTokensMu sync.Mutex
	vaultTokens   = map[string]*vaultTokenEntry{}
)

// vaultIssueToken issues a vault token after second-factor verification passes
func vaultIssueToken(userID string) string {
	b := make([]byte, 16)
	if _, err := randRead(b); err != nil {
		// randRead will not actually fail (the injection point is for tests only); the fallback uses time entropy as a last resort
		now := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(now >> (uint(i%8) * 8))
		}
	}
	token := hex.EncodeToString(b)

	vaultTokensMu.Lock()
	now := time.Now()
	for t, e := range vaultTokens {
		if now.After(e.expiresAt) {
			delete(vaultTokens, t)
		}
	}
	vaultTokens[token] = &vaultTokenEntry{userID: userID, expiresAt: now.Add(vaultTokenTTL)}
	vaultTokensMu.Unlock()
	return token
}

// vaultCheckToken checks whether a vault token is valid and belongs to this user
func vaultCheckToken(token, userID string) bool {
	if token == "" {
		return false
	}
	vaultTokensMu.Lock()
	defer vaultTokensMu.Unlock()
	e, ok := vaultTokens[token]
	if !ok || time.Now().After(e.expiresAt) || e.userID != userID {
		return false
	}
	return true
}

// registerVaultAPI registers vault routes. GET list only needs the login session (the dialog uses it
// to probe for "saved credentials" when opened — exactly the login-session-only connection convenience); PUT/DELETE are management operations,
// requiring X-Vault-Token (the second-factor verification artifact).
func (s *Server) registerVaultAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/remote/vault/verify", s.authService().Middleware(s.handleVaultVerify))
	mux.HandleFunc("/api/remote/vault/credentials", s.authService().Middleware(s.handleVaultCredentials))
	mux.HandleFunc("/api/remote/vault/credentials/", s.authService().Middleware(s.handleVaultCredentialDelete))
	// Generic vault entries (vault-design.md V2/V6/V7: provider read/write/delete surface,
	// NAS targets use nas/<name> entries)
	mux.HandleFunc("/api/remote/vault/entries", s.authService().Middleware(s.handleVaultEntries))
	mux.HandleFunc("/api/remote/vault/entries/", s.authService().Middleware(s.handleVaultEntry))
}

// handleVaultVerify second-factor verification: re-enter login password or TOTP code -> issue vault token
func (s *Server) handleVaultVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Password string `json:"password,omitempty"`
		TOTPCode string `json:"totp_code,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	userInfo, ok := auth.GetUserFromContext(r)
	if !ok || userInfo.UserID == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	var verified bool
	var method string
	switch {
	case req.Password != "":
		// Login password re-verification (bcrypt comparison; VerifyPassword fetches the hash by username internally)
		_, err := s.db.VerifyPassword(userInfo.Username, req.Password)
		verified = err == nil
		method = "password"
	case req.TOTPCode != "":
		valid, _, err := s.db.ValidateTOTPCode(userInfo.UserID, req.TOTPCode)
		verified = err == nil && valid
		method = "totp"
	default:
		http.Error(w, "password or totp_code required", http.StatusBadRequest)
		return
	}

	ip := s.getClientIP(r)
	ua := r.UserAgent()
	if !verified {
		s.auditVaultAction(audit.ActionVaultVerify, userInfo.UserID, userInfo.Username,
			audit.StatusFailure, ip, ua, "", map[string]string{"method": method, "reason": "verification failed"})
		http.Error(w, "Verification failed", http.StatusUnauthorized)
		return
	}

	token := vaultIssueToken(userInfo.UserID)
	s.auditVaultAction(audit.ActionVaultVerify, userInfo.UserID, userInfo.Username,
		audit.StatusSuccess, ip, ua, "", map[string]string{"method": method})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"token":      token,
		"expires_at": time.Now().Add(vaultTokenTTL).Format(time.RFC3339),
	})
}

// handleVaultCredentials GET list (metadata) / PUT save (requires vault token)
func (s *Server) handleVaultCredentials(w http.ResponseWriter, r *http.Request) {
	userInfo, ok := auth.GetUserFromContext(r)
	if !ok || userInfo.UserID == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		list, err := s.db.ListRemoteCredentials(userInfo.UserID)
		if err != nil {
			http.Error(w, "Failed to list credentials", http.StatusInternalServerError)
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]interface{}{"data": list})

	case http.MethodPut:
		if !vaultCheckToken(r.Header.Get("X-Vault-Token"), userInfo.UserID) {
			http.Error(w, "Vault verification required", http.StatusUnauthorized)
			return
		}
		s.handleVaultCredentialUpsert(w, r, userInfo)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleVaultCredentialUpsert(w http.ResponseWriter, r *http.Request, userInfo auth.UserInfo) {
	var req struct {
		AgentID    string `json:"agent_id"`
		Host       string `json:"host"`
		Port       int    `json:"port"`
		Protocol   string `json:"protocol"`
		Username   string `json:"username,omitempty"`
		Domain     string `json:"domain,omitempty"`
		Password   string `json:"password,omitempty"`
		PrivateKey string `json:"private_key,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.AgentID == "" || req.Host == "" || req.Port <= 0 || req.Protocol == "" {
		http.Error(w, "Missing required fields", http.StatusBadRequest)
		return
	}
	switch req.Protocol {
	case "ssh", "rdp", "vnc":
	default:
		http.Error(w, "Invalid protocol", http.StatusBadRequest)
		return
	}
	if req.Password == "" && req.PrivateKey == "" {
		http.Error(w, "password or private_key required", http.StatusBadRequest)
		return
	}

	if err := s.db.UpsertRemoteCredential(&storage.RemoteCredentialInput{
		UserID:     userInfo.UserID,
		AgentID:    req.AgentID,
		Host:       req.Host,
		Port:       req.Port,
		Protocol:   req.Protocol,
		Username:   req.Username,
		Domain:     req.Domain,
		Password:   req.Password,
		PrivateKey: req.PrivateKey,
	}); err != nil {
		http.Error(w, "Failed to save credential", http.StatusInternalServerError)
		return
	}

	s.auditVaultAction(audit.ActionUpdate, userInfo.UserID, userInfo.Username,
		audit.StatusSuccess, s.getClientIP(r), r.UserAgent(),
		req.Protocol+"@"+req.Host, map[string]string{"agent_id": req.AgentID, "host": req.Host, "port": strconv.Itoa(req.Port), "protocol": req.Protocol})

	s.writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
}

// handleVaultCredentialDelete DELETE /api/remote/vault/credentials/{id} (requires vault token)
func (s *Server) handleVaultCredentialDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	userInfo, ok := auth.GetUserFromContext(r)
	if !ok || userInfo.UserID == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if !vaultCheckToken(r.Header.Get("X-Vault-Token"), userInfo.UserID) {
		http.Error(w, "Vault verification required", http.StatusUnauthorized)
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/remote/vault/credentials/")
	id = strings.TrimSpace(id)
	if id == "" {
		http.Error(w, "Missing credential id", http.StatusBadRequest)
		return
	}

	deleted, err := s.db.DeleteRemoteCredential(userInfo.UserID, id)
	if err != nil {
		http.Error(w, "Failed to delete credential", http.StatusInternalServerError)
		return
	}
	if !deleted {
		http.Error(w, "Credential not found", http.StatusNotFound)
		return
	}

	s.auditVaultAction(audit.ActionDelete, userInfo.UserID, userInfo.Username,
		audit.StatusSuccess, s.getClientIP(r), r.UserAgent(), id, nil)

	s.writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
}

// auditVaultAction vault operation audit (details carry only resource identifiers, never credential plaintext)
func (s *Server) auditVaultAction(action, userID, username, status, ip, userAgent, resourceID string, details interface{}) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Log(&audit.LogEntry{
		UserID:     userID,
		Username:   username,
		Action:     action,
		Resource:   audit.ResourceRemoteCredential,
		ResourceID: resourceID,
		Status:     status,
		IP:         ip,
		UserAgent:  userAgent,
		Details:    details,
	})
}
