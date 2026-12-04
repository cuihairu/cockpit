package auth

import (
	"context"
	"net/http"
	"strings"
)

// Middleware is the authentication middleware
func Middleware(next http.HandlerFunc) http.HandlerFunc {
	ensureDefaults()
	return defaultService.Middleware(next)
}

// Middleware is the authentication middleware
func (s *Service) Middleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// get the token from the Authorization header
		authHeader := r.Header.Get("Authorization")
		if authHeader == "" {
			http.Error(w, `{"error":"Authorization header required"}`, http.StatusUnauthorized)
			return
		}

		// check the Bearer prefix
		if !strings.HasPrefix(authHeader, "Bearer ") {
			http.Error(w, `{"error":"Invalid authorization format"}`, http.StatusUnauthorized)
			return
		}

		tokenString := strings.TrimPrefix(authHeader, "Bearer ")

		// validate the token
		claims, err := s.ValidateToken(tokenString)
		if err != nil {
			http.Error(w, `{"error":"Invalid or expired token"}`, http.StatusUnauthorized)
			return
		}

		// store the user info into the request context
		ctx := r.Context()
		ctx = contextWithUser(ctx, claims.UserID, claims.Username, claims.Role)
		r = r.WithContext(ctx)

		next(w, r)
	}
}

// OptionalMiddleware is the optional authentication middleware (does not require login)
func OptionalMiddleware(next http.HandlerFunc) http.HandlerFunc {
	ensureDefaults()
	return defaultService.OptionalMiddleware(next)
}

// OptionalMiddleware is the optional authentication middleware (does not require login)
func (s *Service) OptionalMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authHeader := r.Header.Get("Authorization")
		if authHeader == "" {
			next(w, r)
			return
		}

		if !strings.HasPrefix(authHeader, "Bearer ") {
			next(w, r)
			return
		}

		tokenString := strings.TrimPrefix(authHeader, "Bearer ")
		claims, err := s.ValidateToken(tokenString)
		if err != nil {
			next(w, r)
			return
		}

		ctx := r.Context()
		ctx = contextWithUser(ctx, claims.UserID, claims.Username, claims.Role)
		r = r.WithContext(ctx)

		next(w, r)
	}
}

// user context key
type contextKey string

const userKey contextKey = "user"

func contextWithUser(ctx context.Context, userID, username, role string) context.Context {
	return ContextWithUser(ctx, userID, username, role)
}

// ContextWithUser injects verified user info into the context (exported version: the audit layer
// resolves Bearer before the auth hook and records "who was rejected", see server/middleware.go)
func ContextWithUser(ctx context.Context, userID, username, role string) context.Context {
	return context.WithValue(ctx, userKey, UserInfo{UserID: userID, Username: username, Role: role})
}

// GetUserFromContext gets the user info from the context
func GetUserFromContext(r *http.Request) (UserInfo, bool) {
	user, ok := r.Context().Value(userKey).(UserInfo)
	return user, ok
}

// UserInfo is the user info
type UserInfo struct {
	UserID   string
	Username string
	Role     string
}
