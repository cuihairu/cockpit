package storage

import (
	"crypto/rand"
	"encoding/hex"
	"golang.org/x/crypto/bcrypt"
)

// HashPassword hashes a password (exported)
func HashPassword(password string) (string, error) {
	bytes, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(bytes), err
}

// hashPassword hashes a password (internal use)
func hashPassword(password string) (string, error) {
	return HashPassword(password)
}

// verifyPassword verifies a password
func verifyPassword(hashedPassword, password string) bool {
	err := bcrypt.CompareHashAndPassword([]byte(hashedPassword), []byte(password))
	return err == nil
}

// randRead injection point: go1.26 crypto/rand.Read never fails; the error branch exists only for test coverage.
var randRead = rand.Read

// GenerateAgentSecret generates a random Agent secret (32 bytes, 64 hex characters)
func GenerateAgentSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := randRead(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// HashAgentSecret hashes an Agent secret
func HashAgentSecret(secret string) (string, error) {
	bytes, err := bcrypt.GenerateFromPassword([]byte(secret), bcrypt.DefaultCost)
	return string(bytes), err
}

// VerifyAgentSecret verifies an Agent secret
func VerifyAgentSecret(hash, secret string) bool {
	err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(secret))
	return err == nil
}
