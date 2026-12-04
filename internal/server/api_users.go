package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/cuihairu/cockpit/internal/auth"
	"github.com/cuihairu/cockpit/internal/storage"
)

// handleUsers handles user listing and user creation
func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleUsersList(w, r)
	case http.MethodPost:
		s.handleUserCreate(w, r)
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// handleUsersList gets the user list
func (s *Server) handleUsersList(w http.ResponseWriter, r *http.Request) {
	users, err := s.db.ListUsers()
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to list users")
		return
	}

	s.writeJSON(w, http.StatusOK, users)
}

// CreateUserRequest is a create-user request
type CreateUserRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Email    string `json:"email"`
	Role     string `json:"role"`
}

// handleUserCreate creates a user (RBAC: users:admin)
func (s *Server) handleUserCreate(w http.ResponseWriter, r *http.Request) {
	var req CreateUserRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}

	// Validate input
	if req.Username == "" || req.Password == "" {
		s.handleError(w, r, http.StatusBadRequest, "Username and password are required")
		return
	}

	// Set the default role (viewer = the corresponding semantics of user after the D9 migration; the user role no longer exists)
	if req.Role == "" {
		req.Role = "viewer"
	}
	// The role must be a name that already exists in the role table, otherwise the new user would be denied entirely by fail-closed.
	// Only reject "confirmed missing"; let other errors such as DB failures through — the subsequent write will naturally report 500
	if _, err := s.db.GetRole(req.Role); errors.Is(err, storage.ErrNotFound) {
		s.handleError(w, r, http.StatusBadRequest, "Unknown role")
		return
	}

	// Check whether the username already exists
	_, err := s.db.GetUserByUsername(req.Username)
	if err == nil {
		s.handleError(w, r, http.StatusConflict, "Username already exists")
		return
	}

	// Hash the password
	hashedPassword, err := storage.HashPassword(req.Password)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to hash password")
		return
	}

	// Create the user
	newUser := &storage.User{
		Username: req.Username,
		Password: hashedPassword,
		Email:    req.Email,
		Role:     req.Role,
	}

	if err := s.db.CreateUser(newUser); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to create user")
		return
	}

	// Clear the password before returning
	newUser.Password = ""
	s.writeJSON(w, http.StatusCreated, newUser)
}

// handleUserActions handles user actions
func (s *Server) handleUserActions(w http.ResponseWriter, r *http.Request, path string) {
	parts := strings.Split(path, "/") // the strings.Split result always has at least one element

	userID := parts[0]
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}

	switch {
	case action == "password" && r.Method == http.MethodPost:
		s.handleUserChangePassword(w, r, userID)
	case r.Method == http.MethodPut:
		s.handleUserUpdate(w, r, userID)
	case r.Method == http.MethodDelete:
		s.handleUserDelete(w, r, userID)
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// handleUserDelete deletes a user (RBAC: users:admin; D13 self-protection — cannot delete
// yourself, cannot delete the last valid admin)
func (s *Server) handleUserDelete(w http.ResponseWriter, r *http.Request, id string) {
	// Get the current user
	user, ok := auth.GetUserFromContext(r)
	if !ok {
		s.handleError(w, r, http.StatusUnauthorized, "Unauthorized")
		return
	}

	// Look up the target user
	targetUser, err := s.db.GetUserByID(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "User not found")
		return
	}

	// Cannot delete yourself
	if targetUser.Username == user.Username {
		s.handleError(w, r, http.StatusBadRequest, "Cannot delete yourself")
		return
	}

	// D13: cannot delete the last valid admin (role exists and covers users:admin).
	// The caller holds users:admin and is themselves a valid admin; on the normal path at least
	// themselves remain after excluding the target, so this branch is unreachable — kept as defense
	// in depth if the decision layer changes; reject on count errors too — fail-safe, prefer denying one management op
	if s.roleCoversPerm(targetUser.Role, "users:admin") {
		if n, _ := s.countEffectiveAdmins(targetUser.ID, ""); n == 0 {
			s.handleError(w, r, http.StatusBadRequest, "Cannot delete the last admin")
			return
		}
	}

	if err := s.db.DeleteUser(id); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to delete user")
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{"message": "User deleted"})
}

// UpdateUserRequest is an update-user request
type UpdateUserRequest struct {
	Email string `json:"email"`
	Role  string `json:"role"`
}

// handleUserUpdate updates a user (RBAC: users:admin — the caller always holds the permission,
// scattered admin-string checks have been consolidated; role-name validity is validated against the role table to prevent lockout;
// D13: cannot change your own role, cannot demote the last valid admin)
func (s *Server) handleUserUpdate(w http.ResponseWriter, r *http.Request, id string) {
	// The D13 own-role-change check needs the current user
	user, ok := auth.GetUserFromContext(r)
	if !ok {
		s.handleError(w, r, http.StatusUnauthorized, "Unauthorized")
		return
	}

	// Look up the target user
	targetUser, err := s.db.GetUserByID(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "User not found")
		return
	}

	var req UpdateUserRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}

	// Update the user
	targetUser.Email = req.Email
	if req.Role != "" {
		if _, err := s.db.GetRole(req.Role); errors.Is(err, storage.ErrNotFound) {
			s.handleError(w, r, http.StatusBadRequest, "Unknown role")
			return
		}
		// D13: cannot modify your own role
		if user.UserID == targetUser.ID {
			s.handleError(w, r, http.StatusBadRequest, "Cannot change your own role")
			return
		}
		// D13: cannot demote the last valid admin. The caller holds users:admin and is themselves
		// a valid admin; on the normal path at least themselves remain after excluding the target, so this
		// branch is unreachable — kept as defense in depth; reject on count errors too (fail-safe)
		if req.Role != targetUser.Role &&
			s.roleCoversPerm(targetUser.Role, "users:admin") &&
			!s.roleCoversPerm(req.Role, "users:admin") {
			if n, _ := s.countEffectiveAdmins(targetUser.ID, ""); n == 0 {
				s.handleError(w, r, http.StatusBadRequest, "Cannot demote the last admin")
				return
			}
		}
		targetUser.Role = req.Role
	}

	if err := s.db.UpdateUser(targetUser); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to update user")
		return
	}

	targetUser.Password = ""
	s.writeJSON(w, http.StatusOK, targetUser)
}

// ChangePasswordRequest is a change-password request
type ChangePasswordRequest struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
}

// handleUserChangePassword changes a user's password (RBAC: users:admin — the caller always holds
// the permission; the old-password-exemption decision has likewise moved from the admin string to the users:admin permission point)
func (s *Server) handleUserChangePassword(w http.ResponseWriter, r *http.Request, id string) {
	// Look up the target user
	targetUser, err := s.db.GetUserByID(id)
	if err != nil {
		s.handleError(w, r, http.StatusNotFound, "User not found")
		return
	}

	var req ChangePasswordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}

	// Validate the new password
	if req.NewPassword == "" {
		s.handleError(w, r, http.StatusBadRequest, "New password is required")
		return
	}

	// Without the users:admin permission (e.g. a future restricted role reaching this endpoint), the old password must be verified
	if !s.userHasPerm(r, "users:admin") {
		_, err := s.db.VerifyPassword(targetUser.Username, req.OldPassword)
		if err != nil {
			s.handleError(w, r, http.StatusUnauthorized, "Invalid old password")
			return
		}
	}

	// Hash the new password
	hashedPassword, err := storage.HashPassword(req.NewPassword)
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to hash password")
		return
	}

	// Update the password
	if err := s.db.UpdatePassword(id, hashedPassword); err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to update password")
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{"message": "Password updated"})
}
