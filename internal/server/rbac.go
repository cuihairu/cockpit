package server

// rbac.go route permission decision layer (rbac-design.md part 2): a global middleware, mounted
// inside AuditMiddleware (so 403s are also audit-recorded) and outside each auth hook — it parses
// the Bearer token itself to get the role; a missing/bad token passes through to the inner auth for a 401 (authentication takes priority over
// authorization). It queries the DB per request (D6); a missing role fails closed with 403; the implicit rules are write ⊇ read and
// admin ⊇ write within the same resource.

import (
	"net/http"
	"strings"

	"github.com/cuihairu/cockpit/internal/auth"
)

// resourceRule path prefix → resource; when fixed is non-empty, method derivation is ignored and that
// action is always used: every audit/logs action is a read (export/retrieval are POST too); terminal has only
// write (the GET listing is gated as write too, D11 semantics).
type resourceRule struct {
	prefix string
	res    string
	fixed  string
}

// resourceRules is ordered: longest prefix first, first match wins. Sub-path merge decisions:
// probe/notification → alerts (probe config includes alert thresholds), metrics → inventory
// (infrastructure observation), proxies → proxy, server-backups → backup,
// remote/desktop/vnc → terminal.
var resourceRules = []resourceRule{
	{"/api/docker", "docker", ""},
	{"/api/stacks", "stack", ""},
	{"/api/backups", "backup", ""},
	{"/api/oob", "inventory", ""}, // out-of-band fallback action (WOL): the action lands on an inventory host, gated by the inventory write permission
	{"/api/server-backups", "backup", ""},
	{"/api/probe", "alerts", ""},
	{"/api/notification", "alerts", ""},
	{"/api/proxies", "proxy", ""},
	{"/api/metrics", "inventory", ""},
	{"/api/admin/audit", "audit", "read"},
	{"/api/remote", "terminal", "write"},
	{"/api/recordings", "recordings", ""},
	{"/api/drift/config", "drift", ""},
	{"/api/inventory/consistency", "inventory", ""},
	{"/api/smart/config", "smart", ""},
	{"/api/nas/config", "nas", ""},
	{"/api/logs/search", "logs", "read"},
	{"/api/dns", "dns", ""},
	{"/api/domains", "dns", ""},
	{"/api/overlay/cloud", "overlay", ""},
	{"/api/ddns", "ddns", ""},
	{"/api/acme", "acme", ""},
	{"/api/resources/", "inventory", ""},
	{"/api/alerts", "alerts", ""},
	{"/api/agent-tags", "inventory", ""},    // tags hang off servers, the same inventory resource as /agents/{id}/tags
	{"/api/jobs", "jobs", ""},               // exec Job route-level check (jobs-design D8: GET = ledger read, POST = exec write)
	{"/api/approvals", "approvals", ""},     // approval gate (workflow-design M2d: GET = queue read, approve/reject = write)
	{"/api/workflows", "workflows", ""},     // Workflow orchestration (workflow-design W9: definition CRUD/run/cancel; GET = read, writes = write)
	{"/api/workflow-runs", "workflows", ""}, // run detail/cancel also belong to the workflows surface
	{"/api/cloud", "cloud", ""},             // multi-cloud account ledger and configuration (cloud-provider.md part 2)
	{"/api/agents", "inventory", ""},
}

// agentSubResources maps the sub of /api/agents/{id}/{sub}/... → resource
// (bare /api/agents/{id} detail goes to inventory)
var agentSubResources = map[string]string{
	"files/":    "files",
	"proxy/":    "proxy",
	"cron/":     "cron",
	"services/": "services",
	"nas/":      "nas",
	"drift/":    "drift",
	"domains":   "dns", // D7 read-only inventory/fragment
	"overlay/":  "overlay",
	"smart/":    "smart",
	"firewall/": "firewall",
}

// requiredPerms returns the permission points needed by path+method and whether RBAC governs them:
// governed=false (non-/api/ or an unregistered path) passes through, and unregistered paths fall back to a
// handler 404; an empty perms slice = login is enough (/me, /status, the auth flow).
func requiredPerms(path, method string) (perms []string, governed bool) {
	if !strings.HasPrefix(path, "/api/") {
		return nil, false
	}
	switch {
	case path == "/api/status",
		path == "/api/me" || strings.HasPrefix(path, "/api/me/"),
		strings.HasPrefix(path, "/api/auth/"):
		return nil, true
	case path == "/api/settings":
		return []string{"settings:admin"}, true
	case path == "/api/users" || strings.HasPrefix(path, "/api/users/"):
		return []string{"users:admin"}, true
	case path == "/api/roles" || strings.HasPrefix(path, "/api/roles/"):
		// the whole role-management surface requires only roles:admin (including GET — roles has only the admin action)
		return []string{"roles:admin"}, true
	}
	// acme issue/deploy belong to acme:admin (D3 convention: issuing/revoking are high-risk actions)
	if method == http.MethodPost && strings.HasPrefix(path, "/api/acme/") &&
		(strings.HasSuffix(path, "/issue") || strings.HasSuffix(path, "/deploy")) {
		return []string{"acme:admin"}, true
	}
	// Domain-binding write operations need both dns and proxy write permission (domain-binding D9:
	// whoever is coupled must be authorized; reads keep dns:read)
	if path == "/api/domains" || strings.HasPrefix(path, "/api/domains/") {
		if !isReadMethod(method) {
			return []string{"dns:write", "proxy:write"}, true
		}
	}
	if rest, ok := strings.CutPrefix(path, "/api/agents/"); ok && rest != "" {
		// agent secret reset is a management action
		if strings.HasSuffix(rest, "/secret") {
			return []string{"inventory:write"}, true
		}
		// overlay host-side write operations (join/leave/service) belong to overlay:admin
		// (M3 D28: it can kick a host out of the network, a larger blast radius than the cloud-management write tier,
		// so it must be granted explicitly and operator does not include this tier); reads (status/daemon) stay overlay:read
		if method == http.MethodPost && strings.Contains(rest, "/overlay/") &&
			(strings.HasSuffix(rest, "/join") || strings.HasSuffix(rest, "/leave") ||
				strings.Contains(rest, "/overlay/service")) {
			return []string{"overlay:admin"}, true
		}
		// the service-health probe /agents/{id}/health[/...] belongs to the services surface (the policy layer
		// does not define a separate permission point, service-health-design.md D10; note bare /health has no
		// trailing slash, so agentSubResources's "/health/" prefix does not match)
		if strings.HasSuffix(rest, "/health") || strings.Contains(rest, "/health/") {
			return actionPerm("services", method, ""), true
		}
		// Agent-side log query/tail are read operations — POST also maps to logs:read (the file header stipulates
		// "every audit/logs action is a read (export/retrieval are POST too)", on the same rule as /api/logs/search
		//; the logs resource only has the read tier, so generalized derivation by method would
		// pin query/follow to logs:write — a point absent from every legitimate permission set, so no role
		// (including admin) could pass and the endpoint would be entirely unreachable)
		if strings.Contains(rest, "/logs/") {
			return actionPerm("logs", method, "read"), true
		}
		for sub, res := range agentSubResources {
			if strings.Contains(rest, "/"+sub) {
				return actionPerm(res, method, ""), true
			}
		}
		return actionPerm("inventory", method, ""), true
	}
	for _, rule := range resourceRules {
		if strings.HasPrefix(path, rule.prefix) {
			return actionPerm(rule.res, method, rule.fixed), true
		}
	}
	return nil, false
}

func isReadMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

func actionPerm(res, method, fixed string) []string {
	action := fixed
	if action == "" {
		if isReadMethod(method) {
			action = "read"
		} else {
			action = "write"
		}
	}
	return []string{res + ":" + action}
}

// roleCovers whether a permission list covers a requirement (implicit rules in the file header)
func roleCovers(have []string, need string) bool {
	nRes, nAct, ok := strings.Cut(need, ":")
	if !ok {
		return false
	}
	rank := map[string]int{"read": 1, "write": 2, "admin": 3}
	want := rank[nAct]
	if want == 0 {
		return false
	}
	for _, p := range have {
		hRes, hAct, _ := strings.Cut(p, ":")
		if hRes == nRes && rank[hAct] >= want {
			return true
		}
	}
	return false
}

// userHasPerm whether the current request user (from context) holds a permission point (DB query per request).
// Used for fine-grained checks outside RBAC interception (e.g. the condition for changing a password without the old one).
func (s *Server) userHasPerm(r *http.Request, perm string) bool {
	user, ok := auth.GetUserFromContext(r)
	if !ok {
		return false
	}
	role, err := s.db.GetRole(user.Role)
	if err != nil {
		return false
	}
	return roleCovers(role.Permissions, perm)
}

// roleCoversPerm whether a role name covers a permission point (the role exists in the role table and has enough permission).
// Used for the D13 "effective admin" check: a missing role (ghost roles fail closed) does not count.
func (s *Server) roleCoversPerm(roleName, perm string) bool {
	role, err := s.db.GetRole(roleName)
	if err != nil {
		return false
	}
	return roleCovers(role.Permissions, perm)
}

// countEffectiveAdmins the number of effective admin users: the role exists in the role table and covers
// users:admin. skipUserID/skipRoleName exclude the target user/role from the count —
// D13 decides "whether there is still an admin after this change".
func (s *Server) countEffectiveAdmins(skipUserID, skipRoleName string) (int64, error) {
	roles, err := s.db.ListRoles()
	if err != nil {
		return 0, err
	}
	names := make([]string, 0, len(roles))
	for _, r := range roles {
		if r.Name == skipRoleName {
			continue
		}
		if roleCovers(r.Permissions, "users:admin") {
			names = append(names, r.Name)
		}
	}
	if len(names) == 0 {
		return 0, nil
	}
	return s.db.CountUsersByRoles(names, skipUserID)
}

// RBACMiddleware global permission check (inside AuditMiddleware: 403s also enter the audit chain)
func (s *Server) RBACMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		perms, governed := requiredPerms(r.URL.Path, r.Method)
		if governed && len(perms) > 0 && !s.permitted(w, r, perms) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// permitted checks that the Bearer role covers perms. A missing/bad token passes through (the inner auth
// returns 401); a role missing from the role table fails closed with 403; insufficient permission is 403.
func (s *Server) permitted(w http.ResponseWriter, r *http.Request, perms []string) bool {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return true
	}
	claims, err := s.authService().ValidateToken(strings.TrimPrefix(header, "Bearer "))
	if err != nil {
		return true
	}
	role, err := s.db.GetRole(claims.Role)
	if err != nil {
		http.Error(w, `{"error":"Unknown role"}`, http.StatusForbidden)
		return false
	}
	for _, need := range perms {
		if !roleCovers(role.Permissions, need) {
			http.Error(w, `{"error":"Insufficient permissions"}`, http.StatusForbidden)
			return false
		}
	}
	return true
}
