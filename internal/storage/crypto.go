package storage

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strings"
)

var encryptionKey []byte
var usingDefaultKey = false

// Injection point for the underlying primitives: the production implementations never fail (go1.26 crypto/rand reads
// never fail and the key is always 32 bytes); the error branches exist only for test injection coverage.
var (
	newCipher  = aes.NewCipher
	newGCM     = cipher.NewGCM
	cryptoRand = rand.Reader
)

const defaultKeyPrefix = "change-this-totp-encryption-key"

func init() {
	usingDefaultKey = applyEncryptionKey(os.Getenv("TOTP_ENCRYPTION_KEY"))
}

// applyEncryptionKey derives the global AES key from the given key, reporting whether a default/weak key was used.
// Split out of init only so tests can inject each branch; init behavior is unchanged.
func applyEncryptionKey(key string) bool {
	weak := false
	if key == "" {
		// default key for the development environment
		// WARNING: production must set the TOTP_ENCRYPTION_KEY environment variable!
		// Using the default key makes every instance share the same key, which severely compromises security.
		key = "change-this-totp-encryption-key-in-prod!"
		weak = true
	} else {
		// check whether a default or weak key is in use
		if len(key) < 32 {
			weak = true
		}
		if strings.HasPrefix(key, defaultKeyPrefix) {
			weak = true
		}
	}
	hash := sha256.Sum256([]byte(key))
	encryptionKey = hash[:]
	return weak
}

// IsUsingDefaultKey reports whether the default key is currently in use
func IsUsingDefaultKey() bool {
	return usingDefaultKey
}

// ValidateKey validates key strength
func ValidateKey() error {
	key := os.Getenv("TOTP_ENCRYPTION_KEY")
	if key == "" {
		return fmt.Errorf("TOTP_ENCRYPTION_KEY environment variable is not set")
	}
	if len(key) < 32 {
		return fmt.Errorf("TOTP_ENCRYPTION_KEY must be at least 32 characters long")
	}
	if strings.HasPrefix(key, defaultKeyPrefix) {
		return fmt.Errorf("TOTP_ENCRYPTION_KEY cannot use default/weak key")
	}
	return nil
}

// Encrypt encrypts plaintext with AES-256-GCM
func Encrypt(plaintext string) (string, error) {
	block, err := newCipher(encryptionKey)
	if err != nil {
		return "", err
	}

	gcm, err := newGCM(block)
	if err != nil {
		return "", err
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(cryptoRand, nonce); err != nil {
		return "", err
	}

	ciphertext := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

// Decrypt decrypts ciphertext
func Decrypt(ciphertext string) (string, error) {
	data, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", err
	}

	block, err := newCipher(encryptionKey)
	if err != nil {
		return "", err
	}

	gcm, err := newGCM(block)
	if err != nil {
		return "", err
	}

	nonceSize := gcm.NonceSize()
	if len(data) < nonceSize {
		return "", fmt.Errorf("ciphertext too short")
	}

	nonce, cipherData := data[:nonceSize], data[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, cipherData, nil)
	if err != nil {
		return "", err
	}

	return string(plaintext), nil
}

// GenerateBackupCodes generates 10 backup recovery codes
func GenerateBackupCodes() ([]string, error) {
	codes := make([]string, 10)
	for i := 0; i < 10; i++ {
		// generate 12 random characters
		b := make([]byte, 6)
		if _, err := io.ReadFull(cryptoRand, b); err != nil {
			return nil, err
		}
		code := fmt.Sprintf("%04x-%04x-%04x", b[0:2], b[2:4], b[4:6])
		codes[i] = strings.ToUpper(code)
	}
	return codes, nil
}

// HashBackupCodes SHA256-hashes the backup codes
func HashBackupCodes(codes []string) ([]string, error) {
	hashed := make([]string, len(codes))
	for i, code := range codes {
		hash := sha256.Sum256([]byte(code))
		hashed[i] = fmt.Sprintf("%x", hash)
	}
	return hashed, nil
}

// HashSingleBackupCode hashes a single backup code (used for comparison during verification)
func HashSingleBackupCode(code string) string {
	hash := sha256.Sum256([]byte(code))
	return fmt.Sprintf("%x", hash)
}
