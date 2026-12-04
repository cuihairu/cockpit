package vault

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

// Convergent crypto core (V3/V4): the single source of vault-domain ciphertext.
// KDF: the env key runs a single sha256 round — the same derivation as the existing
// storage/crypto.go, so legacy ciphertext (remote_credentials/TOTP) decrypts without migration.
// Format: new writes are v1:<base64(nonce||gcm(ct))>; reads accept the prefix-less v0 legacy
// format. The version prefix reserves a rewrap path for future key rotation and KDF upgrades.

// Key source (V5): COCKPIT_VAULT_KEY first, then TOTP_ENCRYPTION_KEY (same convention); if
// neither is set a weak default key is used (dev only; PRODUCTION=true rejects it).
const (
	vaultKeyEnv  = "COCKPIT_VAULT_KEY"
	fallbackEnv  = "TOTP_ENCRYPTION_KEY"
	defaultKey   = "change-this-totp-encryption-key-in-prod!"
	// Identical to the weak-key prefix in storage/crypto.go (legacy validation unchanged).
	defaultKeyPrefix = "change-this-totp-encryption-key"
	keyVersionV1     = "v1:"
)

var (
	encryptionKey   []byte
	usingDefaultKey = false

	// Primitive injection points: production never fails; error branches are for test injection only.
	newCipher  = aes.NewCipher
	newGCM     = cipher.NewGCM
	cryptoRand = rand.Reader
)

func init() {
	ApplyKey(resolveKeySecret())
}

// resolveKeySecret fetches the raw key string by source chain (V5): COCKPIT_VAULT_KEY first,
// then TOTP_ENCRYPTION_KEY; when neither is set it returns the weak default key.
func resolveKeySecret() string {
	if v := os.Getenv(vaultKeyEnv); v != "" {
		return v
	}
	if v := os.Getenv(fallbackEnv); v != "" {
		return v
	}
	return defaultKey
}

// ApplyKey derives an AES key from the secret and updates the weak-key flag; it reports whether the
// key turned out weak. Split out only so tests can inject it; init behavior is unchanged.
func ApplyKey(secret string) bool {
	weak := secret == "" || len(secret) < 32 || strings.HasPrefix(secret, defaultKeyPrefix)
	encryptionKey = DeriveKey(secret)
	usingDefaultKey = weak
	return weak
}

// DeriveKey is the single KDF definition site (V3): one sha256 round.
func DeriveKey(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// IsUsingDefaultKey reports whether the weak default key is in use (server startup warning).
func IsUsingDefaultKey() bool { return usingDefaultKey }

// ValidateKey validates the env key strength (PRODUCTION hard validation follows this convention).
func ValidateKey() error {
	secret := resolveKeySecret()
	if secret == defaultKey {
		return fmt.Errorf("%s environment variable is not set", fallbackEnv)
	}
	if len(secret) < 32 {
		return fmt.Errorf("vault key must be at least 32 characters long")
	}
	if strings.HasPrefix(secret, defaultKeyPrefix) {
		return fmt.Errorf("vault key cannot use default/weak key")
	}
	return nil
}

// Encrypt encrypts with the process key (v1 carries a version prefix).
func Encrypt(plaintext string) (string, error) {
	return encryptWith(encryptionKey, plaintext, true)
}

// Decrypt decrypts ciphertext in the v1-prefixed or v0 legacy format.
func Decrypt(ciphertext string) (string, error) {
	return decryptWith(encryptionKey, ciphertext)
}

func encryptWith(key []byte, plaintext string, prefixed bool) (string, error) {
	block, err := newCipher(key)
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
	out := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	b64 := base64.StdEncoding.EncodeToString(out)
	if prefixed {
		return keyVersionV1 + b64, nil
	}
	return b64, nil
}

func decryptWith(key []byte, ciphertext string) (string, error) {
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, keyVersionV1))
	if err != nil {
		return "", fmt.Errorf("vault: ciphertext not base64")
	}
	block, err := newCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := newGCM(block)
	if err != nil {
		return "", err
	}
	nonceSize := gcm.NonceSize()
	if len(data) < nonceSize {
		return "", fmt.Errorf("vault: ciphertext too short")
	}
	plaintext, err := gcm.Open(nil, data[:nonceSize], data[nonceSize:], nil)
	if err != nil {
		return "", fmt.Errorf("vault: ciphertext auth failed")
	}
	return string(plaintext), nil
}
