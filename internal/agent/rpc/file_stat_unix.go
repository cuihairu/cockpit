//go:build unix

package rpc

import (
	"os"
	"syscall"
)

// fileStatOwner gets file owner uid/gid (Lstat semantics, does not follow symlinks).
// Stat_t is unix-specific; the windows side is in file_stat_windows.go (always -1).
func fileStatOwner(path string) (int, int) {
	info, err := os.Lstat(path)
	if err != nil {
		return -1, -1
	}
	// On unix, Sys() is always *syscall.Stat_t after a successful Lstat, so assert directly
	st := info.Sys().(*syscall.Stat_t)
	return int(st.Uid), int(st.Gid)
}
