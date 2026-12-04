package proxy

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Coverage injection point (same agent.go goos pattern): production code always succeeds on in-memory ops
// (ed25519 key generation / PEM serialization never fail); error branches exist only for test injection coverage.
var (
	generateEd25519Key = ed25519.GenerateKey
	marshalPrivateKey  = ssh.MarshalPrivateKey
)

// EnsureSSHKeys makes sure a usable SSH key exists under keyDir.
// If none exists, auto-generate an Ed25519 key pair. Returns the key path used.
func EnsureSSHKeys(keyDir string) (string, error) {
	if keyDir == "" {
		keyDir = defaultSSHDir()
	}

	// A usable key already exists, return it directly
	for _, name := range defaultKeyNames {
		keyPath := filepath.Join(keyDir, name)
		if _, err := os.Stat(keyPath); err == nil {
			return keyPath, nil
		}
	}

	// No key, auto-generate Ed25519
	if err := os.MkdirAll(keyDir, 0700); err != nil {
		return "", fmt.Errorf("create ssh dir %s: %w", keyDir, err)
	}

	_, priv, err := generateEd25519Key(rand.Reader)
	if err != nil {
		return "", fmt.Errorf("generate ed25519 key: %w", err)
	}

	// Serialize the private key to PEM
	privDER, err := marshalPrivateKey(priv, "cockpit-agent@auto")
	if err != nil {
		return "", fmt.Errorf("marshal private key: %w", err)
	}
	privPEM := pem.EncodeToMemory(privDER)

	keyPath := filepath.Join(keyDir, "id_ed25519")
	if err := os.WriteFile(keyPath, privPEM, 0600); err != nil {
		return "", fmt.Errorf("write private key: %w", err)
	}

	// Write the public key
	pub, _ := ssh.NewPublicKey(priv.Public())
	pubLine := string(ssh.MarshalAuthorizedKey(pub))
	pubPath := keyPath + ".pub"
	if err := os.WriteFile(pubPath, []byte(pubLine), 0644); err != nil {
		return "", fmt.Errorf("write public key: %w", err)
	}

	log.Printf("Auto-generated SSH key: %s", keyPath)
	return keyPath, nil
}

// Default private key file names (ordered by priority)
var defaultKeyNames = []string{
	"id_ed25519",
	"id_rsa",
	"id_ecdsa",
	"id_dsa",
}

// defaultSSHDir returns the default SSH key directory.
// COCKPIT_SSH_KEYS env var first; then the actually logged-in user's (SUDO_USER) ~/.ssh/;
// finally fall back to the current user's ~/.ssh/.
func defaultSSHDir() string {
	// Environment variable takes priority
	if dir := os.Getenv("COCKPIT_SSH_KEYS"); dir != "" {
		return dir
	}
	// under sudo, SUDO_USER points at the real user
	if sudoUser := os.Getenv("SUDO_USER"); sudoUser != "" {
		if u, err := os.UserHomeDir(); err == nil {
			// /home/{SUDO_USER}/.ssh
			return filepath.Join(filepath.Dir(filepath.Dir(u)), sudoUser, ".ssh")
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".ssh")
}

// LoadDefaultSSHKeys loads default SSH private keys from keyDir.
// Scans the defaultKeyNames list and returns every successfully parsed AuthMethod.
// Uses defaultSSHDir() when keyDir is empty.
func LoadDefaultSSHKeys(keyDir string) ([]ssh.AuthMethod, error) {
	if keyDir == "" {
		keyDir = defaultSSHDir()
	}

	var methods []ssh.AuthMethod
	for _, name := range defaultKeyNames {
		keyPath := filepath.Join(keyDir, name)
		data, err := os.ReadFile(keyPath)
		if err != nil {
			continue // file missing, skip
		}
		signer, err := ssh.ParsePrivateKey(data)
		if err != nil {
			continue // parse failed (maybe passphrase protected), skip
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}
	return methods, nil
}

// LoadSSHKeyFromFile loads a single SSH private key from the given path.
func LoadSSHKeyFromFile(keyPath string) (ssh.AuthMethod, error) {
	data, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("read key %s: %w", keyPath, err)
	}
	signer, err := ssh.ParsePrivateKey(data)
	if err != nil {
		return nil, fmt.Errorf("parse key %s: %w", keyPath, err)
	}
	return ssh.PublicKeys(signer), nil
}

// HasPrivateKeyFiles reports whether keyDir holds any usable private key file.
func HasPrivateKeyFiles(keyDir string) bool {
	if keyDir == "" {
		keyDir = defaultSSHDir()
	}
	for _, name := range defaultKeyNames {
		path := filepath.Join(keyDir, name)
		if _, err := os.Stat(path); err == nil {
			// check the matching .pub file also exists (confirm it is a key pair)
			pubPath := path + ".pub"
			if _, err := os.Stat(pubPath); err == nil {
				return true
			}
		}
	}
	return false
}

// ListSSHKeyNames returns the usable private key file names under keyDir.
func ListSSHKeyNames(keyDir string) []string {
	if keyDir == "" {
		keyDir = defaultSSHDir()
	}

	entries, err := os.ReadDir(keyDir)
	if err != nil {
		return nil
	}

	var keys []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasSuffix(name, ".pub") || strings.HasPrefix(name, ".") {
			continue
		}
		// check whether it is a private key file
		for _, def := range defaultKeyNames {
			if name == def {
				keys = append(keys, name)
				break
			}
		}
	}
	return keys
}
