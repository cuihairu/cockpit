// Side channels: container/host commands (split out of main.go by responsibility); on failure returns "" (errors are
// recorded as separate evidence, not mixed into assertion text — a marker word inside an error string would cause false positives).
package main

import (
	"os"
	"strings"
)

// dockerExec container side channel to read files/run commands; on failure returns "" (errors are
// recorded as separate evidence, not mixed into assertion text — a marker word inside an error string would cause false positives)
func dockerExec(args ...string) string {
	out, err := dockerExecCmd(args...)
	if err != nil {
		ev("[sidechannel] docker exec 失败: %v: %s", err, strings.TrimSpace(string(out)))
		return ""
	}
	return strings.TrimSpace(string(out))
}

// hostReadFile host side channel (S4 host sshd scenario); on failure returns "" just like above
func hostReadFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		ev("[sidechannel] host read 失败: %v", err)
		return ""
	}
	return strings.TrimSpace(string(b))
}

func fileReadCmd(p string) string { return "cat " + p }
