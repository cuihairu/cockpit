//go:build darwin

// Package darwin macOS platform adaptation (agent-core ②): machine identity / launchd service interaction.
// Platform branching lives only in this directory.
package darwin

import (
	"bytes"
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ============ macOS launchd interaction layer (service-design.md D10, P4 platform consolidation) ============
//
// This file only does OS interaction (direct launchctl argv calls, enumerating and reading the LaunchDaemons dirs);
// plist / launchctl list parsing, ServiceUnit mapping and label/verb validation stay in the rpc layer
// (no build tag, testable in Linux CI). Only the system domain is handled (same premise as the systemd side
// that the agent runs as root).

// DaemonDirs are the LaunchDaemons directories scanned (D10.1: excludes the user-domain LaunchAgents)
var DaemonDirs = []string{
	"/Library/LaunchDaemons",
	"/System/Library/LaunchDaemons",
}

// Run calls launchctl argv directly (timeout governed by the caller's ctx) and returns the raw
// stdout/stderr triple in the same shape as Commander; assembling the error summary is left to the caller
func Run(ctx context.Context, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, "launchctl", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// Plist is one already-read LaunchDaemons plist file
type Plist struct {
	Path string // file path (→ ServiceUnit.Description)
	Data []byte // raw content (parsed by the caller)
}

// DaemonPlists enumerates the *.plist files under DaemonDirs and reads their content: a missing directory is ignored
// (defending against unusual environments where /System is absent), and a single file read failure is skipped (logged)
func DaemonPlists() []Plist {
	var out []Plist
	for _, dir := range DaemonDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".plist") {
				continue
			}
			path := filepath.Join(dir, e.Name())
			data, err := os.ReadFile(path)
			if err != nil {
				log.Printf("launchd scan: read %s: %v", path, err)
				continue
			}
			out = append(out, Plist{Path: path, Data: data})
		}
	}
	return out
}
