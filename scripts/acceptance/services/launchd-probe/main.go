//go:build darwin

// macOS launchd service-management real-environment acceptance probe (the acceptance-checklist
// "service management (three backends)" macOS launchd row, the cockpit todo.md "macOS launchd service management" entry, checklist:251).
// It goes through the provider entry LaunchdServiceProvider down the same chain as production. Two layers by privilege need:
//
//	[validation layer / no privilege required] validateLaunchdUnit runs before any launchctl execution
//	  (service_launchd_darwin.go:125), so both label-whitelist and verb-whitelist rejections
//	  can be exercised in a non-admin session:
//	  T1 an illegal label (../etc/passwd contains /) is rejected (path-traversal surface; the label regex
//	     in service_launchd_model.go:35 excludes / and spaces)
//	  T2 the unknown verb nuke is rejected by the whitelist
//	  T3 reload is rejected by the whitelist (launchd has no reload, D10.3;
//	     frontend half: Services/index.tsx only renders the reload button when isSystemd)
//	  T4 the error pass-through mechanism: a legal verb aimed at a nonexistent label → the raw launchctl error text
//	     comes back with `launchctl <args>` context and is not swallowed (after a kickstart failure
//	     findLaunchdPlist cannot locate the plist and keeps the original kickstart error,
//	     service_launchd_darwin.go:149)—non-root can already prove the pass-through chain
//
//	[launchctl execution layer / needs root + a dedicated test daemon] kickstart/bootout/enable/
//	  disable acting on the system domain requires root; real-machine start/stop, auto-start switching and the kickstart-failure fallback
//	  to the bootstrap path (D10.3) need a temporary LaunchDaemon (system services untouched)—this probe
//	  marks it honestly as BLOCKED pending re-verification in a root session with a test daemon, never faking a pass.
//	  Under a root session (euid==0) it additionally runs the list observation layer (launchctl list + plist scan
//	  merged, ActiveState value domain), still without executing action verbs.
//
// Evidence lands in .acceptance/services/evidence/. No LaunchDaemon is installed/removed and system services are untouched.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/cuihairu/cockpit/internal/agent/rpc"
)

var pass, fail, blocked int

func check(id, cond string, ok bool, detail string) {
	if ok {
		pass++
		fmt.Printf("PASS  %s  %s — %s\n", id, cond, detail)
	} else {
		fail++
		fmt.Printf("FAIL  %s  %s — %s\n", id, cond, detail)
	}
}

func block(id, cond, detail string) {
	blocked++
	fmt.Printf("BLOCK %s  %s — %s\n", id, cond, detail)
}

func errDetail(err error) string {
	if err == nil {
		return "err=nil"
	}
	return "err=" + err.Error()
}

func main() {
	p := rpc.NewLaunchdServiceProvider()

	// ===== validation layer (no privilege required, validate runs before launchctl) =====

	// T1 illegal label (path-traversal surface) is rejected before launchctl
	_, err := p.Call("action", map[string]interface{}{"name": "../etc/passwd", "action": "start"})
	check("T1", "非法 label 被拒（路径穿越面，label 正则不含 /）",
		err != nil && strings.Contains(err.Error(), "invalid launchd label"), errDetail(err))

	// T2 unknown verb is rejected before launchctl
	_, err = p.Call("action", map[string]interface{}{"name": "com.example.probe", "action": "nuke"})
	check("T2", "未知动词被拒",
		err != nil && strings.Contains(err.Error(), "unsupported action"), errDetail(err))

	// T3 reload is rejected by the whitelist (launchd has no reload, D10.3)
	_, err = p.Call("action", map[string]interface{}{"name": "com.example.probe", "action": "reload"})
	check("T3", "reload 被动词白名单拒（launchd 后端无 reload）",
		err != nil && strings.Contains(err.Error(), "unsupported action"), errDetail(err))

	// T4 error pass-through: a legal verb aimed at a nonexistent label, raw launchctl error text passed through with context
	_, err = p.Call("action", map[string]interface{}{"name": "com.cockpit.probe.nonexistent", "action": "start"})
	check("T4", "launchctl 错误原文带上下文透传到 provider（不被吞）",
		err != nil && strings.Contains(err.Error(), "launchctl kickstart"), errDetail(err))

	// ===== launchctl execution layer (needs root + a dedicated test daemon) =====

	if os.Geteuid() == 0 {
		runListLayer(p)
	} else {
		block("T5", "list 观测层（launchctl list + plist 扫描合并、ActiveState 值域）",
			"非 root 会话（euid!=0）launchctl list 仅用户域，system 域观测需 root agent 复验")
	}
	block("T6", "启停/自启切换 + kickstart 失败回退 bootstrap 路径实测（checklist:251）",
		"需 root 会话 + 临时 LaunchDaemon（不碰系统服务），真机复验")

	fmt.Printf("\n=== RESULT %d PASS / %d FAIL / %d BLOCKED ===\n", pass, fail, blocked)
	if fail > 0 {
		os.Exit(1)
	}
}

// runListLayer runs only in a root session: the full list-observation chain, still without executing action verbs
func runListLayer(p *rpc.LaunchdServiceProvider) {
	res, err := p.Call("list", nil)
	if err != nil {
		check("T5a", "list 无错", false, errDetail(err))
		return
	}
	units := res.(map[string]interface{})["services"].([]rpc.ServiceUnit)
	check("T5b", "list 非空", len(units) > 0, fmt.Sprintf("%d 服务", len(units)))
	goodActive := map[string]bool{"active": true, "inactive": true, "failed": true}
	bad := 0
	for _, u := range units {
		if !goodActive[u.ActiveState] {
			bad++
		}
	}
	check("T5c", "ActiveState 值域", bad == 0, fmt.Sprintf("%d 越界", bad))
}
