package server

import (
	"encoding/json"
	"net/http"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/storage"
)

// TOTP flow injection points: the error branches of backup codes/encryption/
// hashing/session issuance are only reachable via crypto/rand failure or storage errors; production paths always succeed, for test coverage only.
var (
	storageGenerateBackupCodes = storage.GenerateBackupCodes
	storageEncrypt             = storage.Encrypt
	storageHashBackupCodes     = storage.HashBackupCodes
)

// TOTPGenerateResponse TOTP generation response
type TOTPGenerateResponse struct {
	Secret      string   `json:"secret"`
	QRCode      string   `json:"qr_code"`
	BackupCodes []string `json:"backup_codes"`
}

// TOTPVerifyRequest TOTP verification request
type TOTPVerifyRequest struct {
	Code     string `json:"code"`
	TmpToken string `json:"tmp_token,omitempty"`
}

// TOTPVerifyResponse TOTP verification response
type TOTPVerifyResponse struct {
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expires_at"`
	UserID    string `json:"user_id"`
	Username  string `json:"username"`
	Role      string `json:"role"`
}

// TOTPEnableRequest TOTP enable request
type TOTPEnableRequest struct {
	Code string `json:"code"`
}

// TOTPDisableRequest TOTP disable request
type TOTPDisableRequest struct {
	Code string `json:"code"`
}

// totpTmpData TOTP temporary storage data
type totpTmpData struct {
	Secret      string
	BackupCodes []string
}

// TOTP temporary storage (production should use Redis)
var totpTmpStore = make(map[string]*totpTmpData)

// handleTOTPGenerate handles the TOTP generation request
func (s *Server) handleTOTPGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	authUser, ok := auth.GetUserFromContext(r)
	if !ok || authUser.UserID == "" {
		http.Error(w, `{"error":"Unauthorized"}`, http.StatusUnauthorized)
		return
	}
	userID := authUser.UserID

	// Get user info
	user, err := s.db.GetUserByID(userID)
	if err != nil {
		http.Error(w, `{"error":"User not found"}`, http.StatusNotFound)
		return
	}

	// Generate TOTP secret
	secret, err := auth.GenerateTOTPSecret(user.Username, "Cockpit")
	if err != nil {
		http.Error(w, `{"error":"Failed to generate TOTP"}`, http.StatusInternalServerError)
		return
	}

	// Generate backup codes
	backupCodes, err := storageGenerateBackupCodes()
	if err != nil {
		http.Error(w, `{"error":"Failed to generate backup codes"}`, http.StatusInternalServerError)
		return
	}

	// Encrypt the secret
	encryptedSecret, err := storageEncrypt(secret)
	if err != nil {
		http.Error(w, `{"error":"Failed to encrypt secret"}`, http.StatusInternalServerError)
		return
	}

	// Hash backup codes
	hashedBackupCodes, err := storageHashBackupCodes(backupCodes)
	if err != nil {
		http.Error(w, `{"error":"Failed to hash backup codes"}`, http.StatusInternalServerError)
		return
	}

	// Save temporarily (persisted only upon enable)
	tmpStorageKey := "totp_tmp_" + userID
	totpTmpStore[tmpStorageKey] = &totpTmpData{
		Secret:      encryptedSecret,
		BackupCodes: hashedBackupCodes,
	}

	// Generate QR code URL
	qrCodeURL, err := auth.GenerateTOTPURL(secret, user.Username, "Cockpit")
	if err != nil {
		http.Error(w, `{"error":"Failed to generate QR code"}`, http.StatusInternalServerError)
		return
	}

	response := TOTPGenerateResponse{
		Secret:      secret,
		QRCode:      qrCodeURL,
		BackupCodes: backupCodes,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// handleTOTPEnable handles the TOTP enable request
func (s *Server) handleTOTPEnable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	authUser, ok := auth.GetUserFromContext(r)
	if !ok || authUser.UserID == "" {
		http.Error(w, `{"error":"Unauthorized"}`, http.StatusUnauthorized)
		return
	}
	userID := authUser.UserID

	var req TOTPEnableRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid request body"}`, http.StatusBadRequest)
		return
	}

	// Get the temporarily stored TOTP data
	tmpStorageKey := "totp_tmp_" + userID
	tmpData, exists := totpTmpStore[tmpStorageKey]
	if !exists {
		http.Error(w, `{"error":"TOTP setup not initiated. Please generate TOTP first."}`, http.StatusBadRequest)
		return
	}

	// Decrypt the secret for verification
	secret, err := storage.Decrypt(tmpData.Secret)
	if err != nil {
		delete(totpTmpStore, tmpStorageKey)
		http.Error(w, `{"error":"Invalid TOTP data"}`, http.StatusInternalServerError)
		return
	}

	// Verify the TOTP code
	if !auth.ValidateTOTP(secret, req.Code) {
		http.Error(w, `{"error":"Invalid TOTP code"}`, http.StatusBadRequest)
		return
	}

	// Enable TOTP
	err = s.db.EnableTOTP(userID, tmpData.Secret, tmpData.BackupCodes)
	if err != nil {
		http.Error(w, `{"error":"Failed to enable TOTP"}`, http.StatusInternalServerError)
		return
	}

	// Clear temporary data
	delete(totpTmpStore, tmpStorageKey)

	// Record audit log
	user, _ := s.db.GetUserByID(userID)
	s.audit.LogSuccess(user.Username, audit.ActionTOTPEnable, "totp", userID, nil, s.getClientIP(r), r.UserAgent())

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "success", "message": "TOTP enabled successfully"})
}

// handleTOTPVerify handles the TOTP verification request (second factor at login)
func (s *Server) handleTOTPVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	var req TOTPVerifyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid request body"}`, http.StatusBadRequest)
		return
	}

	// Validate temporary token
	userID, valid := auth.ValidateTmpToken(req.TmpToken)
	if !valid {
		http.Error(w, `{"error":"Invalid or expired temporary token"}`, http.StatusUnauthorized)
		return
	}

	// Get user info
	user, err := s.db.GetUserByID(userID)
	if err != nil {
		http.Error(w, `{"error":"User not found"}`, http.StatusNotFound)
		return
	}

	// Check whether TOTP is enabled
	if !user.TOTPEnabled {
		http.Error(w, `{"error":"TOTP not enabled for this user"}`, http.StatusBadRequest)
		return
	}

	// Verify the TOTP code or backup code
	isValid, isBackup, err := s.db.ValidateTOTPCode(userID, req.Code)
	if err != nil || !isValid {
		// Record failed audit log
		s.audit.LogFailure(user.Username, audit.ActionTOTPVerify, "totp", userID, nil, s.getClientIP(r), r.UserAgent())
		http.Error(w, `{"error":"Invalid TOTP code"}`, http.StatusUnauthorized)
		return
	}

	// Consume temporary token
	auth.ConsumeTmpToken(req.TmpToken)

	// Generate auth token
	token, err := serviceGenerateToken(s.authService(), user.ID, user.Username, user.Role)
	if err != nil {
		http.Error(w, `{"error":"Failed to generate token"}`, http.StatusInternalServerError)
		return
	}

	// Record successful audit log
	s.audit.LogSuccess(user.Username, audit.ActionTOTPVerify, "totp", userID, map[string]bool{"used_backup": isBackup}, s.getClientIP(r), r.UserAgent())

	response := TOTPVerifyResponse{
		Token:     token,
		ExpiresAt: 0,
		UserID:    user.ID,
		Username:  user.Username,
		Role:      user.Role,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// handleTOTPDisable handles the TOTP disable request
func (s *Server) handleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	authUser, ok := auth.GetUserFromContext(r)
	if !ok || authUser.UserID == "" {
		http.Error(w, `{"error":"Unauthorized"}`, http.StatusUnauthorized)
		return
	}
	userID := authUser.UserID

	var req TOTPDisableRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid request body"}`, http.StatusBadRequest)
		return
	}

	// Get user info
	user, err := s.db.GetUserByID(userID)
	if err != nil {
		http.Error(w, `{"error":"User not found"}`, http.StatusNotFound)
		return
	}

	// Check whether TOTP is enabled
	if !user.TOTPEnabled {
		http.Error(w, `{"error":"TOTP not enabled for this user"}`, http.StatusBadRequest)
		return
	}

	// Verify the TOTP code
	isValid, _, err := s.db.ValidateTOTPCode(userID, req.Code)
	if err != nil || !isValid {
		http.Error(w, `{"error":"Invalid TOTP code"}`, http.StatusBadRequest)
		return
	}

	// Disable TOTP
	err = s.db.DisableTOTP(userID)
	if err != nil {
		http.Error(w, `{"error":"Failed to disable TOTP"}`, http.StatusInternalServerError)
		return
	}

	// Record audit log
	s.audit.LogSuccess(user.Username, audit.ActionTOTPDisable, "totp", userID, nil, s.getClientIP(r), r.UserAgent())

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "success", "message": "TOTP disabled successfully"})
}
