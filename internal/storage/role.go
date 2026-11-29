package storage

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
)

// Roles and permissions (see docs/guide/rbac-design.md): user → role → permission.
// This file is the single source of truth for the valid permission set (the resourceActions table);
// built-in role lists and role-write validation both derive from it; the server's route table references them by string.

var (
	// ErrBuiltinRole is returned when a built-in role is modified/deleted (D12: definitions live in code)
	ErrBuiltinRole = errors.New("builtin role cannot be modified or deleted")
	// ErrRoleInUse is returned when a role is still referenced by users (a soft-referenced delete would make those users fail-closed and deny everything)
	ErrRoleInUse = errors.New("role is still assigned to users")
	// ErrInvalidPermission is returned when a permission is outside the valid set (custom role whitelist validation)
	ErrInvalidPermission = errors.New("permission not in the allowed set")
	// ErrEmptyRoleName is returned when the role name is empty
	ErrEmptyRoleName = errors.New("role name is required")
)

// resourceActions is the D3 permission list: resource → allowed action set.
// action ∈ read/write/admin; by convention write ⊇ read, admin ⊇ write (judged on the server side).
var resourceActions = map[string][]string{
	"inventory": {"read", "write"},
	"files":     {"read", "write"},
	"logs":      {"read"},
	"terminal":  {"write"},
	"docker":    {"read", "write"},
	"stack":     {"read", "write"},
	"cron":      {"read", "write"},
	"backup":    {"read", "write"},
	"acme":      {"read", "write", "admin"},
	"dns":       {"read", "write"},
	"ddns":      {"read", "write"},
	"proxy":     {"read", "write"},
	"overlay":   {"read", "write", "admin"},
	"drift":     {"read", "write"},
	"nas":       {"read", "write"},
	"alerts":    {"read", "write"},
	"audit":     {"read"},
	"users":     {"admin"},
	"roles":     {"admin"},
	"settings":  {"admin"},
	// Batch 2 additions: systemd services / SMART disks / session recordings (reconciled into the D3 list when implemented)
	"services":   {"read", "write"},
	"smart":      {"read", "write"},
	"recordings": {"read", "write"},
	// Firewall observability (firewall-design.md D10): M1 read-only snapshots, single read tier
	"firewall": {"read"},
	// Executable jobs (jobs-design.md): both read and write are execution-state operations
	// (write=create a run, read=list/details view)
	"jobs": {"read", "write"},
	// Workflow orchestration (workflow-design.md W9): read=definition/run ledger, write=CRUD/run/cancel
	"workflows": {"read", "write"},
	// Approval gate (workflow-design.md M2d; rbac.go /api/approvals gate):
	// read=approval queue, write=approve/reject. Missing registration 403s every endpoint and the menu never renders.
	"approvals": {"read", "write"},
	// Multi-cloud account onboarding (cloud-provider.md part 2): read=account ledger (no credential plaintext),
	// write=secret references and account config; real cloud resource actions extend in later parts.
	"cloud": {"read", "write"},
}

// PermissionValid reports whether a permission falls inside the D3 list.
func PermissionValid(perm string) bool {
	i := strings.LastIndex(perm, ":")
	if i <= 0 {
		return false
	}
	for _, a := range resourceActions[perm[:i]] {
		if perm[i+1:] == a {
			return true
		}
	}
	return false
}

// allPermissions lists every valid permission (this is the admin role's set).
func allPermissions() []string {
	var out []string
	// A fixed resource order keeps seed results stable (map iteration is unordered)
	for _, res := range []string{
		"inventory", "files", "logs", "terminal", "docker", "stack", "cron",
		"backup", "acme", "dns", "ddns", "proxy", "overlay", "drift", "nas",
		"alerts", "audit", "users", "roles", "settings",
		"services", "smart", "recordings", "jobs", "workflows", "firewall",
		"approvals", "cloud",
	} {
		for _, a := range resourceActions[res] {
			out = append(out, res+":"+a)
		}
	}
	return out
}

// operatorPermissions grants read+write on all modules (terminal:write, acme:admin included),
// no users/roles/settings (D8); no overlay:admin (M3 D28: local join/leave can knock a host off
// the network, a blast radius beyond operator's daily work; must be granted explicitly)
func operatorPermissions() []string {
	out := make([]string, 0, len(allPermissions()))
	for _, p := range allPermissions() {
		switch p {
		case "users:admin", "roles:admin", "settings:admin", "overlay:admin":
		default:
			out = append(out, p)
		}
	}
	return out
}

// viewerPermissions is read-only across all modules, no terminal (D8).
func viewerPermissions() []string {
	var out []string
	for _, p := range allPermissions() {
		if strings.HasSuffix(p, ":read") {
			out = append(out, p)
		}
	}
	return out
}

// builtinRoles defines the built-in roles (D8); seeding takes these permissions as authoritative.
var builtinRoles = []struct {
	name        string
	permissions []string
}{
	{"admin", allPermissions()},
	{"operator", operatorPermissions()},
	{"viewer", viewerPermissions()},
}

// Role is the role table (D4): name as primary key, permissions as JSON, and a built-in flag.
// User.role keeps the role name as a string (soft reference, no foreign key).
type Role struct {
	Name        string    `gorm:"primaryKey;size:64" json:"name"`
	Permissions []string  `gorm:"serializer:json" json:"permissions"`
	Builtin     bool      `json:"builtin"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// ListRoles returns all roles (sorted by name).
func (d *DB) ListRoles() ([]*Role, error) {
	var list []*Role
	if err := d.db.Order("name").Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

// GetRole returns a role by name.
func (d *DB) GetRole(name string) (*Role, error) {
	var r Role
	if err := d.db.First(&r, "name = ?", name).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &r, nil
}

// CreateRole creates a custom role: non-empty name, no builtin-name collision, all permissions valid.
func (d *DB) CreateRole(role *Role) error {
	if err := validateCustomRole(role); err != nil {
		return err
	}
	return d.db.Create(role).Error
}

// UpdateRole updates a custom role's permission list (built-in roles are rejected).
func (d *DB) UpdateRole(role *Role) error {
	existing, err := d.GetRole(role.Name)
	if err != nil {
		return err
	}
	if existing.Builtin {
		return ErrBuiltinRole
	}
	if err := validatePermissions(role.Permissions); err != nil {
		return err
	}
	// serializer:json fields skip Updates(map)'s schema serialization; marshal JSON manually
	// (same precedent as agentUpdateFields); []string marshaling cannot fail, so err is ignored
	b, _ := json.Marshal(role.Permissions)
	return d.db.Model(existing).Updates(map[string]interface{}{
		"permissions": string(b),
	}).Error
}

// DeleteRole deletes a custom role (built-in rejected; still-referenced-by-users rejected — deleting
// would leave those users unable to find their role and fail-closed deny everything, like locking the account).
// The reference count runs before reading the role (order is semantically neutral; Count's error branch lands first on the close path).
func (d *DB) DeleteRole(name string) error {
	var count int64
	if err := d.db.Model(&User{}).Where("role = ?", name).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return ErrRoleInUse
	}
	existing, err := d.GetRole(name)
	if err != nil {
		return err
	}
	if existing.Builtin {
		return ErrBuiltinRole
	}
	return d.db.Delete(&Role{}, "name = ?", name).Error
}

// CountUsersByRoles counts users whose role name is in the set (the query half of the D13
// effective-admin count; the server side filters role names with roleCovers). skipUserID
// excludes the target user of the hypothetical change itself.
func (d *DB) CountUsersByRoles(roleNames []string, skipUserID string) (int64, error) {
	q := d.db.Model(&User{}).Where("role IN ?", roleNames)
	if skipUserID != "" {
		q = q.Where("id != ?", skipUserID)
	}
	var count int64
	if err := q.Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

// SeedRoles idempotently seeds built-in roles (run automatically on Open): missing ones are created;
// drifted ones have permissions overwritten from code (built-ins are not user-editable — D12 — so
// version upgrades must adjust the built-in lists; same-named custom roles are absorbed as builtin).
// Steady state (roles consistent, no legacy users) writes nothing — the read-only reopen scenario
// (server tests' DB error injection) must not trigger a write. Then the D9 legacy migration runs:
// role=user → viewer (user today means no write permission, semantics hold).
func (d *DB) SeedRoles() error {
	for _, b := range builtinRoles {
		var existing Role
		err := d.db.First(&existing, "name = ?", b.name).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			role := &Role{Name: b.name, Permissions: b.permissions, Builtin: true}
			if err := d.db.Create(role).Error; err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if existing.Builtin && samePermissions(existing.Permissions, b.permissions) {
				continue
			}
			existing.Permissions = b.permissions
			existing.Builtin = true
			if err := d.db.Save(&existing).Error; err != nil {
				return err
			}
		}
	}
	var legacy int64
	if err := d.db.Model(&User{}).Where("role = ?", "user").Count(&legacy).Error; err != nil {
		return err
	}
	if legacy == 0 {
		return nil
	}
	return d.db.Model(&User{}).Where("role = ?", "user").Update("role", "viewer").Error
}

// samePermissions compares permission lists for unordered equality.
func samePermissions(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]bool, len(a))
	for _, p := range a {
		set[p] = true
	}
	for _, p := range b {
		if !set[p] {
			return false
		}
	}
	return true
}

// validateCustomRole validates creation: non-empty name, no builtin-name collision (anti-impersonation), valid permissions.
func validateCustomRole(role *Role) error {
	if role.Name == "" {
		return ErrEmptyRoleName
	}
	for _, b := range builtinRoles {
		if role.Name == b.name {
			return ErrBuiltinRole
		}
	}
	return validatePermissions(role.Permissions)
}

// validatePermissions runs the permission whitelist check (D12: custom role permissions must be in the list).
func validatePermissions(perms []string) error {
	for _, p := range perms {
		if !PermissionValid(p) {
			return ErrInvalidPermission
		}
	}
	return nil
}
