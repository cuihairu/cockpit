package rpc

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"
)

// passwdPath is a coverage injection point (same pattern as internal/agent agent.go goos): default is the
// production path; same-package tests inject a nonexistent path to cover the "cannot read passwd → fall
// back to root" branch, restoring via defer before/after injection. The only reader is inferUsername (synchronous RPC test calls).
var passwdPath = "/etc/passwd"

// SSHProvider is the remote SSH key management Provider.
// It provides the getDefaultKey action: returns the default SSH private key PEM for guacd authentication.
type SSHProvider struct {
	keyDir string
}

func NewSSHProvider(keyDir string) *SSHProvider {
	return &SSHProvider{keyDir: keyDir}
}

func (p *SSHProvider) Type() string { return "ssh" }

func (p *SSHProvider) Call(action string, params map[string]interface{}) (interface{}, error) {
	switch action {
	case "getDefaultKey":
		return p.getDefaultKey()
	default:
		return nil, fmt.Errorf("unknown action: %s", action)
	}
}

// getDefaultKey returns the default SSH private key PEM and the matching username.
func (p *SSHProvider) getDefaultKey() (interface{}, error) {
	dir := p.keyDir
	if dir == "" {
		dir = defaultSSHDir()
	}

	// Scan in priority order
	for _, name := range []string{"id_ed25519", "id_rsa", "id_ecdsa", "id_dsa"} {
		keyPath := filepath.Join(dir, name)
		data, err := os.ReadFile(keyPath)
		if err != nil {
			continue
		}
		// Verify it is a valid private key
		if _, err := ssh.ParsePrivateKey(data); err != nil {
			continue
		}
		// Infer the username: prefer SUDO_USER, then root
		username := inferUsername()
		return map[string]interface{}{
			"privateKey": string(data),
			"username":   username,
			"keyFile":    name,
		}, nil
	}

	return nil, fmt.Errorf("no usable SSH private key found in %s", dir)
}

func defaultSSHDir() string {
	if dir := os.Getenv("COCKPIT_SSH_KEYS"); dir != "" {
		return dir
	}
	if sudoUser := os.Getenv("SUDO_USER"); sudoUser != "" {
		if home := os.Getenv("HOME"); home != "" {
			return filepath.Join(filepath.Dir(filepath.Dir(home)), sudoUser, ".ssh")
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".ssh")
}

func inferUsername() string {
	if u := os.Getenv("SUDO_USER"); u != "" {
		return u
	}
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	// Read the current UID from /etc/passwd (for passwdPath see the package-level injection point comment)
	if out, err := os.ReadFile(passwdPath); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			parts := strings.Split(line, ":")
			if len(parts) >= 3 && parts[2] == "0" {
				return parts[0]
			}
		}
	}
	return "root"
}
