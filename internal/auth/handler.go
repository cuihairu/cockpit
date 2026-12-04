package auth

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/storage"
)

// LoginRequest login request
type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// LoginResponse login response
type LoginResponse struct {
	Token        string `json:"token,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	UserID       string `json:"user_id"`
	Username     string `json:"username"`
	Role         string `json:"role,omitempty"`
	RequiresTOTP bool   `json:"requires_totp"`
	TmpToken     string `json:"tmp_token,omitempty"`
}

// DB storage interface (injected at runtime)
var DB *storage.DB

// InitDB initializes the database connection
func InitDB(db *storage.DB) {
	DB = db
	ensureDefaults()
	defaultService.SetDB(db)
}

// InitAdmin initializes the admin user
func InitAdmin(db *storage.DB, username, password string) error {
	return db.InitAdminUser(username, password)
}

// HandleLogin handles login
func HandleLogin(w http.ResponseWriter, r *http.Request) {
	ensureDefaults()
	defaultService.HandleLogin(w, r)
}

// HandleLogin handles login
func (s *Service) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	var req LoginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid request body"}`, http.StatusBadRequest)
		return
	}

	// verify username and password
	db := s.DB()
	if db == nil {
		http.Error(w, `{"error":"Authentication service unavailable"}`, http.StatusInternalServerError)
		return
	}
	user, err := db.VerifyPassword(req.Username, req.Password)
	if err != nil {
		http.Error(w, `{"error":"Invalid username or password"}`, http.StatusUnauthorized)
		return
	}

	// check whether TOTP is enabled
	if user.TOTPEnabled {
		tmpToken := generateTmpToken(user.ID)
		response := LoginResponse{
			UserID:       user.ID,
			Username:     user.Username,
			RequiresTOTP: true,
			TmpToken:     tmpToken,
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(response)
		return
	}

	// generate the token (signLoginToken injection point: under HS256 + []byte key
	// SignedString cannot fail, the error branch only exists for test coverage)
	token, err := signLoginToken(s, user.ID, user.Username, user.Role)
	if err != nil {
		http.Error(w, `{"error":"Failed to generate token"}`, http.StatusInternalServerError)
		return
	}

	// return the token
	response := LoginResponse{
		Token:     token,
		ExpiresAt: 0,
		UserID:    user.ID,
		Username:  user.Username,
		Role:      user.Role,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// HandleRefresh handles token refresh
func HandleRefresh(w http.ResponseWriter, r *http.Request) {
	ensureDefaults()
	defaultService.HandleRefresh(w, r)
}

// HandleRefresh handles token refresh
func (s *Service) HandleRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"Method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}

	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		http.Error(w, `{"error":"Authorization header required"}`, http.StatusUnauthorized)
		return
	}

	if !strings.HasPrefix(authHeader, "Bearer ") {
		http.Error(w, `{"error":"Invalid authorization format"}`, http.StatusUnauthorized)
		return
	}
	tokenString := strings.TrimPrefix(authHeader, "Bearer ")

	newToken, err := s.RefreshToken(tokenString)
	if err != nil {
		http.Error(w, `{"error":"Invalid token"}`, http.StatusUnauthorized)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"token": newToken})
}

// DB returns the auth service's current database.
func (s *Service) DB() *storage.DB {
	if s == nil {
		return DB
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.db
}

// TmpTokenData temporary token data
type TmpTokenData struct {
	UserID    string
	ExpiresAt time.Time
}

// temporary token store (production should use Redis)
var tmpTokenStore = make(map[string]*TmpTokenData)
var tmpTokenStoreMutex sync.RWMutex

// signLoginToken injection point: Service.GenerateToken in production.
var signLoginToken = (*Service).GenerateToken

// generateTmpToken generates a temporary token
func generateTmpToken(userID string) string {
	// generate 32 random bytes
	b := make([]byte, 32)
	if _, err := randRead(b); err != nil {
		// if random generation fails, fall back to a timestamp
		return fmt.Sprintf("tmp_%d_%s", time.Now().UnixNano(), userID)
	}
	token := hex.EncodeToString(b)

	tmpTokenStoreMutex.Lock()
	defer tmpTokenStoreMutex.Unlock()

	tmpTokenStore[token] = &TmpTokenData{
		UserID:    userID,
		ExpiresAt: time.Now().Add(5 * time.Minute),
	}

	return token
}

// ValidateTmpToken validates a temporary token (exported for external use)
func ValidateTmpToken(token string) (string, bool) {
	tmpTokenStoreMutex.RLock()
	defer tmpTokenStoreMutex.RUnlock()

	data, exists := tmpTokenStore[token]
	if !exists {
		return "", false
	}

	// check whether it is expired
	if time.Now().After(data.ExpiresAt) {
		return "", false
	}

	return data.UserID, true
}

// ConsumeTmpToken consumes a temporary token (deleted after validation, exported for external use)
func ConsumeTmpToken(token string) bool {
	tmpTokenStoreMutex.Lock()
	defer tmpTokenStoreMutex.Unlock()

	data, exists := tmpTokenStore[token]
	if !exists {
		return false
	}

	// check whether it is expired
	if time.Now().After(data.ExpiresAt) {
		delete(tmpTokenStore, token)
		return false
	}

	delete(tmpTokenStore, token)
	return true
}
