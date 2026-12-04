package server

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/storage"
)

const forgotPasswordPublicMessage = "如果该用户存在，重置邮件已发送"

func writeForgotPasswordResponse(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(auth.ForgotPasswordResponse{Message: forgotPasswordPublicMessage})
}

// handleForgotPassword handles a forgot-password request
func (s *Server) handleForgotPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	var req auth.ForgotPasswordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid request body"}`, http.StatusBadRequest)
		return
	}

	if req.Username == "" {
		http.Error(w, `{"error":"Username is required"}`, http.StatusBadRequest)
		return
	}

	// Look up the user
	user, err := s.db.GetUserByUsername(req.Username)
	if err != nil {
		// User-not-found and query errors return identically, so account existence is not leaked.
		writeForgotPasswordResponse(w)
		return
	}

	// Check whether the user has an email
	if user.Email == "" {
		writeForgotPasswordResponse(w)
		return
	}

	// Generate the reset token and verification code
	token, code, err := authGenerateResetToken(user.ID, user.Email)
	if err != nil {
		// Token generation failure likewise must not create an externally enumerable response branch.
		writeForgotPasswordResponse(w)
		return
	}

	// Send the email (async, does not block the response)
	go func() {
		if err := auth.SendPasswordResetEmail(user.Email, user.Username, code, token); err != nil {
			// Log the error but do not expose it to the user
			printf("Failed to send reset email: %v", err)
		}
	}()

	// The response does not return the email (even masked, it could still be used for account enumeration).
	writeForgotPasswordResponse(w)
}

// handleResetPassword handles a password reset request
func (s *Server) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	var req auth.ResetPasswordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid request body"}`, http.StatusBadRequest)
		return
	}

	if req.Token == "" || req.NewPassword == "" {
		http.Error(w, `{"error":"Token and new password are required"}`, http.StatusBadRequest)
		return
	}

	if len(req.NewPassword) < 6 {
		http.Error(w, `{"error":"Password must be at least 6 characters"}`, http.StatusBadRequest)
		return
	}

	// Validate the token
	data, err := auth.ValidateResetToken(req.Token)
	if err != nil {
		http.Error(w, `{"error":"Invalid or expired reset token"}`, http.StatusUnauthorized)
		return
	}

	// If a verification code was provided, it must also be validated
	if req.Code != "" {
		_, err = auth.ValidateResetCode(req.Token, req.Code)
		if err != nil {
			http.Error(w, `{"error":"Invalid verification code"}`, http.StatusUnauthorized)
			return
		}
	}

	// Hash the new password
	hashedPassword, err := storage.HashPassword(req.NewPassword)
	if err != nil {
		http.Error(w, `{"error":"Failed to process password"}`, http.StatusInternalServerError)
		return
	}

	// Update the password
	if err := s.db.UpdatePassword(data.UserID, hashedPassword); err != nil {
		http.Error(w, `{"error":"Failed to update password"}`, http.StatusInternalServerError)
		return
	}

	// Consume the token (single use)
	auth.ConsumeResetToken(req.Token)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"message": "密码已成功重置，请使用新密码登录",
	})
}

// handleVerifyResetCode validates a reset verification code
func (s *Server) handleVerifyResetCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Token string `json:"token"`
		Code  string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid request body"}`, http.StatusBadRequest)
		return
	}

	// Validate the token and verification code
	_, err := auth.ValidateResetCode(req.Token, req.Code)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"valid": false,
			"error": "Invalid or expired code",
		})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"valid":   true,
		"message": "验证码正确",
	})
}

// printf logs a message (S9: it used to be a no-op that swallowed email-send errors, now it logs for real)
func printf(format string, args ...interface{}) {
	log.Printf(format, args...)
}
