package server

import (
	"encoding/json"
	"net/http"

	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/storage"
)

// handleCurrentUser gets the current user's info
func (s *Server) handleCurrentUser(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	authUser, ok := auth.GetUserFromContext(r)
	if !ok || authUser.UserID == "" {
		s.handleError(w, r, http.StatusUnauthorized, "Unauthorized")
		return
	}

	user, err := s.db.GetUserByID(authUser.UserID)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "User not found")
		return
	}

	// return user info (password excluded). permissions expands the role table (P1 note 5:
	// the data source for the frontend's menu pruning and button show/hide); ghost roles / DB failure → empty list,
	// consistent with the decision layer's fail-closed semantics (everything is pruned in the frontend, nothing extra is exposed)
	permissions := make([]string, 0)
	if role, err := s.db.GetRole(user.Role); err == nil && len(role.Permissions) > 0 {
		permissions = role.Permissions
	}

	response := map[string]interface{}{
		"id":            user.ID,
		"username":      user.Username,
		"email":         user.Email,
		"phone":         user.Phone,
		"department":    user.Department,
		"role":          user.Role,
		"permissions":   permissions,
		"totp_enabled":  user.TOTPEnabled,
		"totp_setup_at": user.TOTPSetupAt,
		"created_at":    user.CreatedAt,
		"updated_at":    user.UpdatedAt,
	}

	s.writeJSON(w, http.StatusOK, response)
}

// handleCurrentUserPassword changes the current user's password
func (s *Server) handleCurrentUserPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	userInfo, ok := auth.GetUserFromContext(r)
	if !ok || userInfo.UserID == "" {
		s.handleError(w, r, http.StatusUnauthorized, "Unauthorized")
		return
	}

	user, err := s.db.GetUserByID(userInfo.UserID)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "User not found")
		return
	}

	// supports both field namings (the frontend uses currentPassword/newPassword)
	type ChangePasswordRequestAlt struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
		OldPassword     string `json:"old_password,omitempty"`
	}

	var req ChangePasswordRequestAlt
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}

	oldPassword := req.OldPassword
	if oldPassword == "" {
		oldPassword = req.CurrentPassword
	}

	// validate the new password
	if req.NewPassword == "" {
		s.handleError(w, r, http.StatusBadRequest, "New password is required")
		return
	}

	if len(req.NewPassword) < 6 {
		s.handleError(w, r, http.StatusBadRequest, "New password must be at least 6 characters")
		return
	}

	// validate the old password
	_, err = s.db.VerifyPassword(user.Username, oldPassword)
	if err != nil {
		s.handleError(w, r, http.StatusUnauthorized, "Invalid current password")
		return
	}

	// hash the new password
	hashedPassword, err := storage.HashPassword(req.NewPassword)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to hash password")
		return
	}

	// update the password
	if err := s.db.UpdatePassword(userInfo.UserID, hashedPassword); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to update password")
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{"message": "Password updated successfully"})
}

// handleCurrentUserProfile updates the current user's info (email/phone/department)
//
// corresponds to the frontend's PUT /api/me/profile.
func (s *Server) handleCurrentUserProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut && r.Method != http.MethodPost {
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	userInfo, ok := auth.GetUserFromContext(r)
	if !ok || userInfo.UserID == "" {
		s.handleError(w, r, http.StatusUnauthorized, "Unauthorized")
		return
	}

	user, err := s.db.GetUserByID(userInfo.UserID)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "User not found")
		return
	}

	var req struct {
		Email      *string `json:"email"`
		Phone      *string `json:"phone"`
		Department *string `json:"department"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}

	// use pointers to distinguish "field not passed" from "explicitly cleared".
	if req.Email != nil {
		user.Email = *req.Email
	}
	if req.Phone != nil {
		user.Phone = *req.Phone
	}
	if req.Department != nil {
		user.Department = *req.Department
	}

	if err := s.db.UpdateUser(user); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to update profile")
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"message":    "Profile updated successfully",
		"id":         user.ID,
		"username":   user.Username,
		"email":      user.Email,
		"phone":      user.Phone,
		"department": user.Department,
	})
}

// handleSettings saves the frontend UI preference settings
//
// corresponds to the frontend's PUT /api/settings.
// This round's design: the frontend UI preferences are actually persisted in the frontend's localStorage,
// the backend only returns success for frontend-call compatibility; an extension point is reserved for future server-side persistence.
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut && r.Method != http.MethodPost {
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	// parse the body to verify the format is valid
	var req map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"message": "Settings saved",
	})
}
