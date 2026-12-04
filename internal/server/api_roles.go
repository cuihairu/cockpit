package server

// api_roles.go role CRUD API (rbac-design.md note 4): /api/roles as a whole
// requires roles:admin only (registered in the RBAC permission table, GET included). Role create/delete/update themselves are non-GET
// requests; auditing is recorded uniformly by AuditMiddleware (D14); write constraints for custom roles
// (reject builtin, permission-point whitelist, reject deletion while referenced) live in the storage layer (see role.go);
// this file only does error mapping and the D13 self-protection.

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/cuihairu/cockpit/internal/storage"
)

// handleRoles GET role list / POST create custom role
func (s *Server) handleRoles(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.handleRolesList(w, r)
	case http.MethodPost:
		s.handleRoleCreate(w, r)
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// handleRolesList role list (including builtin roles)
func (s *Server) handleRolesList(w http.ResponseWriter, r *http.Request) {
	roles, err := s.db.ListRoles()
	if err != nil {
		s.handleError(w, r, http.StatusInternalServerError, "Failed to list roles")
		return
	}
	s.writeJSON(w, http.StatusOK, roles)
}

// handleRoleCreate creates a custom role
func (s *Server) handleRoleCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string   `json:"name"`
		Permissions []string `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}

	// collision with an existing role (builtin or custom) → 409; impersonating a builtin name is rejected by CreateRole
	// (different semantics: a builtin cannot be created under the same name). DB failure passes through — CreateRole reports it naturally
	if _, err := s.db.GetRole(req.Name); err == nil {
		s.handleError(w, r, http.StatusConflict, "Role already exists")
		return
	}

	role := &storage.Role{Name: req.Name, Permissions: req.Permissions}
	if err := s.db.CreateRole(role); err != nil {
		switch {
		case errors.Is(err, storage.ErrEmptyRoleName),
			errors.Is(err, storage.ErrBuiltinRole),
			errors.Is(err, storage.ErrInvalidPermission):
			s.handleError(w, r, http.StatusBadRequest, err.Error())
		default:
			s.handleError(w, r, http.StatusInternalServerError, "Failed to create role")
		}
		return
	}

	s.writeJSON(w, http.StatusCreated, role)
}

// handleRoleActions PUT/DELETE for /api/roles/{name}
func (s *Server) handleRoleActions(w http.ResponseWriter, r *http.Request, path string) {
	parts := strings.Split(path, "/") // strings.Split result has at least one element
	name := parts[0]

	switch r.Method {
	case http.MethodPut:
		s.handleRoleUpdate(w, r, name)
	case http.MethodDelete:
		s.handleRoleDelete(w, r, name)
	default:
		s.handleError(w, r, http.StatusMethodNotAllowed, "Method not allowed")
	}
}

// handleRoleUpdate updates custom role permissions (builtin rejected — per D12 the code is the definition)
func (s *Server) handleRoleUpdate(w http.ResponseWriter, r *http.Request, name string) {
	existing, err := s.db.GetRole(name)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			s.handleError(w, r, http.StatusNotFound, "Role not found")
			return
		}
		s.handleError(w, r, http.StatusInternalServerError, "Failed to get role")
		return
	}

	var req struct {
		Permissions []string `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.handleError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}

	// D13: cannot demote the last effective admin. After stripping users:admin, if there is no longer
	// any admin user holding an effective role (a roles:admin operator need not hold users:admin;
	// this path is genuinely reachable), reject — otherwise no one in the system could manage users anymore; a count
	// error is likewise rejected (fail-safe)
	if roleCovers(existing.Permissions, "users:admin") && !roleCovers(req.Permissions, "users:admin") {
		if n, _ := s.countEffectiveAdmins("", name); n == 0 {
			s.handleError(w, r, http.StatusBadRequest, "Cannot demote the last admin")
			return
		}
	}

	updated := &storage.Role{Name: name, Permissions: req.Permissions}
	if err := s.db.UpdateRole(updated); err != nil {
		switch {
		case errors.Is(err, storage.ErrBuiltinRole),
			errors.Is(err, storage.ErrInvalidPermission):
			s.handleError(w, r, http.StatusBadRequest, err.Error())
		default:
			s.handleError(w, r, http.StatusInternalServerError, "Failed to update role")
		}
		return
	}

	s.writeJSON(w, http.StatusOK, updated)
}

// handleRoleDelete deletes a custom role (builtin rejected; still-referenced rejected — deleting it would
// leave those users fail-closed with all denials, equivalent to locking the account)
func (s *Server) handleRoleDelete(w http.ResponseWriter, r *http.Request, name string) {
	if err := s.db.DeleteRole(name); err != nil {
		switch {
		case errors.Is(err, storage.ErrBuiltinRole):
			s.handleError(w, r, http.StatusBadRequest, err.Error())
		case errors.Is(err, storage.ErrRoleInUse):
			s.handleError(w, r, http.StatusConflict, "Role is still assigned to users")
		case errors.Is(err, storage.ErrNotFound):
			s.handleError(w, r, http.StatusNotFound, "Role not found")
		default:
			s.handleError(w, r, http.StatusInternalServerError, "Failed to delete role")
		}
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{"message": "Role deleted"})
}
