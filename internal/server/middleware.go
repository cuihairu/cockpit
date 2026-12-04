package server

import (
	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/auth"
	"net/http"
	"os"
	"strings"
)

// responseWriter response writer
type responseWriter struct {
	http.ResponseWriter
	statusCode int
	written    bool
}

func (r *responseWriter) WriteHeader(code int) {
	if !r.written {
		r.statusCode = code
		r.written = true
		r.ResponseWriter.WriteHeader(code)
	}
}

func (r *responseWriter) Write(b []byte) (int, error) {
	if !r.written {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(b)
}

// Flush passes through the underlying Flusher. When log tailing (NDJSON frame-by-frame push) goes through the audit chain, if the wrapper
// drops http.Flusher, handleAgentLogsFollow's w.(http.Flusher) assertion always fails,
// and the whole streaming surface 500s with "streaming unsupported" — the same class of lesson as /ws's Hijacker,
// but here the interface is passed through instead of skipping the audit (follow start/stop should still enter the audit chain)
func (r *responseWriter) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// apiBodyLimit request-body cap for the whole API (review fix batch P1-3): truncated uniformly
// before decoding inside handlers, to prevent giant request bodies from OOMing the unauthenticated (login) and authenticated surfaces. The largest legitimate body =
// 1MB file-chunk base64 JSON (≈1.4MB), so 8MB leaves ample headroom; tighter per-endpoint caps
// (unitFile 256KB / healthConfig 16KB / overlay 4KB) are enforced by each handler's own
// MaxBytesReader. WS upgrades do not read the body, so the wrapper has no effect (after Hijack the header is invalid).
const apiBodyLimit = 8 << 20

// bodyLimitMiddleware wraps every API request body in MaxBytesReader (last stop before the mux)
func (s *Server) bodyLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, apiBodyLimit)
		}
		next.ServeHTTP(w, r)
	})
}

// CORSMiddleware handles API cross-origin responses and preflight requests uniformly.
func (s *Server) CORSMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}

		setCORSHeaders(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func setCORSHeaders(w http.ResponseWriter) {
	allowed := os.Getenv("ALLOWED_ORIGINS")
	if allowed != "" {
		w.Header().Set("Access-Control-Allow-Origin", allowed)
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
}

// AuditMiddleware audit-log middleware
func (s *Server) AuditMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// WebSocket upgrades need the http.Hijacker interface; the wrapper would break that interface,
		// making gorilla/websocket report "response does not implement http.Hijacker".
		// So WebSocket paths pass through directly, skipping the audit (WS sessions are covered by the dedicated remote-control audit).
		if r.URL.Path == "/ws" ||
			r.URL.Path == "/api/remote/terminal" ||
			r.URL.Path == "/api/remote/guacamole" {
			next.ServeHTTP(w, r)
			return
		}

		// Save the original response writer
		wrapped := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}

		// D14: optional authentication — a valid Bearer puts the user into ctx first. When the RBAC
		// decision layer 403-short-circuits it never reaches the inner auth hook, so this guarantees the audit records "who" was denied;
		// the inner auth is idempotent (re-parsing overwrites, semantics unchanged)
		if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
			if claims, err := s.authService().ValidateToken(strings.TrimPrefix(header, "Bearer ")); err == nil {
				ctx := auth.ContextWithUser(r.Context(), claims.UserID, claims.Username, claims.Role)
				r = r.WithContext(ctx)
			}
		}

		// Handle the request (during processing, the auth middleware sets the user context)
		next.ServeHTTP(wrapped, r)

		// After handling completes, try to get the user info
		// The auth middleware has already run by now, so the context should contain the user info
		username := "anonymous"
		userID := ""
		if userInfo, ok := auth.GetUserFromContext(r); ok {
			username = userInfo.Username
			userID = userInfo.UserID
		}

		// Record the audit log (only paths that need auditing)
		if s.shouldAudit(r.Method, r.URL.Path, wrapped.statusCode) {
			action := s.getActionFromMethod(r.Method)
			resource := s.getResourceFromPath(r.URL.Path)

			details := map[string]interface{}{
				"method":      r.Method,
				"path":        r.URL.Path,
				"query":       r.URL.RawQuery,
				"status_code": wrapped.statusCode,
			}

			s.audit.Log(&audit.LogEntry{
				UserID:     userID,
				Username:   username,
				Action:     action,
				Resource:   resource,
				ResourceID: s.getResourceIDFromPath(r.URL.Path),
				Details:    details,
				IP:         s.getClientIP(r),
				UserAgent:  r.UserAgent(),
				Status:     s.getStatusFromStatusCode(wrapped.statusCode),
			})
		}
	})
}

// shouldAudit decides whether auditing is needed. statusCode is the response code just written: D14 —
// API 403s (permission denials, including those produced by the RBAC decision layer) are always recorded, GETs too, to
// surface insufficient permission configuration and probing behavior
func (s *Server) shouldAudit(method, path string, statusCode int) bool {
	// Do not record health checks, static assets, etc.
	if path == "/health" || path == "/api/status" {
		return false
	}

	// API 403 is always recorded (permission denial)
	if statusCode == http.StatusForbidden && strings.HasPrefix(path, "/api/") {
		return true
	}

	// Do not record GET requests (query operations)
	if method == "GET" && !strings.HasPrefix(path, "/api/admin") {
		return false
	}

	// Record all API requests
	return strings.HasPrefix(path, "/api/")
}

// getActionFromMethod maps an HTTP method to an action type
func (s *Server) getActionFromMethod(method string) string {
	switch method {
	case "GET":
		return audit.ActionView
	case "POST":
		return audit.ActionCreate
	case "PUT", "PATCH":
		return audit.ActionUpdate
	case "DELETE":
		return audit.ActionDelete
	default:
		return "unknown"
	}
}

// getResourceFromPath extracts the resource type from the path
func (s *Server) getResourceFromPath(path string) string {
	if !strings.HasPrefix(path, "/api/") {
		return "unknown"
	}

	// Strip the /api/ prefix (a strings.Split result has at least one element, no empty check needed)
	return strings.Split(strings.TrimPrefix(path, "/api/"), "/")[0]
}

// getResourceIDFromPath extracts the resource ID from the path
func (s *Server) getResourceIDFromPath(path string) string {
	parts := strings.Split(path, "/")
	return parts[len(parts)-1]
}

// getClientIP gets the client IP
func (s *Server) getClientIP(r *http.Request) string {
	// Check the X-Forwarded-For header
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		// Take the first IP
		if idx := strings.Index(xff, ","); idx != -1 {
			return strings.TrimSpace(xff[:idx])
		}
		return xff
	}

	// Check the X-Real-IP header
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		return xri
	}

	// Use RemoteAddr
	return r.RemoteAddr
}

// getStatusFromStatusCode maps a status code to a status
func (s *Server) getStatusFromStatusCode(statusCode int) string {
	if statusCode >= 200 && statusCode < 300 {
		return audit.StatusSuccess
	}
	return audit.StatusFailure
}
