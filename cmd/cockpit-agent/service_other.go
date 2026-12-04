//go:build !windows

package main

import (
	"fmt"
	"io"
)

// handleService service registration is not supported on non-Windows platforms: systemd/launchd
// forms are handled by install.sh / distro mechanisms; this path prints guidance, not a silent failure
func handleService(args []string, stdout io.Writer) int {
	_ = args
	fmt.Fprintln(stdout, "service 命令仅支持 Windows（服务注册/开机自启）。")
	fmt.Fprintln(stdout, "Linux/macOS 请使用 install.sh 或系统服务管理器（systemd/launchd）。")
	return 1
}

// redirectServiceStart non-Windows has no SCM context and never intercepts start
func redirectServiceStart(args []string, stdout io.Writer) bool {
	_ = args
	_ = stdout
	return false
}
