package auth

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"os"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/storage"
	"github.com/golang-jwt/jwt/v5"
)

// randRead injection point: go1.26 crypto/rand.Read never fails; the error branch is for test coverage only.
var randRead = rand.Read

var (
	// defaultsOnce guards lazy initialization of the package-level default secret/service.
	// The old implementation used init(): every binary importing this package
	// (including the `cockpit sync` CLI, which never issues tokens) would run
	// resolveSecret at startup and emit a pure-noise WARNING when JWT_SECRET
	// was missing. Imports now have zero side effects; secret resolution and the warning are deferred until first use.
	defaultsOnce   sync.Once
	jwtSecret      []byte
	jwtExpiration  time.Duration = 24 * time.Hour // default 24 hours
	defaultService *Service
)

// ensureDefaults resolves JWT_SECRET and builds the default service on first use.
// The semantics match the pre-change init() point by point: env first; if missing, a random secret plus WARNING;
// on randRead failure fall back to "change-me". sync.Once keeps the in-process secret constant and makes the concurrent
// first trigger race-free. Note this function only affects the package-level
// default service; the NewService instance the server actually uses is always constructed independently, so behavior is unchanged.
func ensureDefaults() {
	defaultsOnce.Do(func() {
		jwtSecret = resolveSecret(os.Getenv("JWT_SECRET"))
		defaultService = &Service{
			secret:     cloneBytes(jwtSecret),
			expiration: jwtExpiration,
		}
	})
}

// Options Auth service configuration.
type Options struct {
	Secret     string
	Expiration time.Duration
}

// Service wraps the authentication dependencies so the server does not depend on package-level global state at runtime.
type Service struct {
	db         *storage.DB
	mu         sync.RWMutex
	secret     []byte
	expiration time.Duration
}

// NewService creates an auth service instance.
func NewService(db *storage.DB, opts Options) *Service {
	expiration := opts.Expiration
	if expiration <= 0 {
		expiration = 24 * time.Hour
	}
	return &Service{
		db:         db,
		secret:     resolveSecret(opts.Secret),
		expiration: expiration,
	}
}

// SetDB sets the database used by the auth service.
func (s *Service) SetDB(db *storage.DB) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.db = db
}

// SetSecret sets the auth service JWT secret.
func (s *Service) SetSecret(secret string) {
	if secret == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secret = []byte(secret)
}

// SetExpiration sets the auth service JWT expiration.
func (s *Service) SetExpiration(expiration time.Duration) {
	if expiration <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expiration = expiration
}

// SetSecret sets the JWT secret
func SetSecret(secret string) {
	if secret != "" {
		ensureDefaults()
		jwtSecret = []byte(secret)
		defaultService.SetSecret(secret)
	}
}

// SetExpiration sets the JWT token expiration
func SetExpiration(expiration time.Duration) {
	if expiration > 0 {
		ensureDefaults()
		jwtExpiration = expiration
		defaultService.SetExpiration(expiration)
	}
}

// SecretFingerprint returns a fingerprint of the current secret (for diagnostics)
func SecretFingerprint() string {
	ensureDefaults()
	if len(jwtSecret) < 4 {
		return hex.EncodeToString(jwtSecret)
	}
	return hex.EncodeToString(jwtSecret[:4])
}

// Claims JWT claims
type Claims struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
	Role     string `json:"role"`
	jwt.RegisteredClaims
}

// GenerateToken generates a JWT token
func GenerateToken(userID, username, role string) (string, error) {
	ensureDefaults()
	return defaultService.GenerateToken(userID, username, role)
}

// GenerateToken generates a JWT token
func (s *Service) GenerateToken(userID, username, role string) (string, error) {
	secret, expiration := s.jwtConfig()
	claims := Claims{
		UserID:   userID,
		Username: username,
		Role:     role,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(expiration)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			NotBefore: jwt.NewNumericDate(time.Now()),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(secret)
}

// ValidateToken validates a JWT token
func ValidateToken(tokenString string) (*Claims, error) {
	ensureDefaults()
	return defaultService.ValidateToken(tokenString)
}

// ValidateToken validates a JWT token
func (s *Service) ValidateToken(tokenString string) (*Claims, error) {
	secret, _ := s.jwtConfig()
	token, err := jwt.ParseWithClaims(tokenString, &Claims{}, func(token *jwt.Token) (interface{}, error) {
		return secret, nil
	})

	if err != nil {
		return nil, err
	}

	// ParseWithClaims returns a nil error only if the token passed signature
	// and expiry validation, so the Claims type assertion must then succeed.
	return token.Claims.(*Claims), nil
}

// RefreshToken refreshes a token
func RefreshToken(tokenString string) (string, error) {
	ensureDefaults()
	return defaultService.RefreshToken(tokenString)
}

// RefreshToken refreshes a token
func (s *Service) RefreshToken(tokenString string) (string, error) {
	claims, err := s.ValidateToken(tokenString)
	if err != nil {
		return "", err
	}

	// If the token is still more than 1 hour from expiry, return it as-is
	if claims.ExpiresAt.Time.After(time.Now().Add(1 * time.Hour)) {
		return tokenString, nil
	}

	return s.GenerateToken(claims.UserID, claims.Username, claims.Role)
}

func (s *Service) jwtConfig() ([]byte, time.Duration) {
	if s == nil {
		// Belt-and-suspenders: even if a future entry point forgets to call ensure
		// explicitly, a nil service still resolves defaults before reading the secret (signing with an empty secret is an absolute security floor that must never happen).
		ensureDefaults()
		return cloneBytes(jwtSecret), jwtExpiration
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	secret := cloneBytes(s.secret)
	if len(secret) == 0 {
		secret = resolveSecret("")
	}
	expiration := s.expiration
	if expiration <= 0 {
		expiration = 24 * time.Hour
	}
	return secret, expiration
}

func resolveSecret(secret string) []byte {
	if secret != "" {
		return []byte(secret)
	}

	// Generate a random secret and print a warning.
	b := make([]byte, 32)
	if _, err := randRead(b); err != nil {
		log.Printf("WARNING: failed to generate random JWT secret: %v", err)
		return []byte("change-me")
	}
	log.Println("WARNING: JWT_SECRET not set, using random secret. Tokens will not survive restarts.")
	return b
}

func cloneBytes(src []byte) []byte {
	dst := make([]byte, len(src))
	copy(dst, src)
	return dst
}
