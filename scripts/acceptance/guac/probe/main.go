// Protocol-level acceptance probe for remote protocols Guacamole SSH/RDP/VNC.
//
// As a "browser client" hitting the local cockpit: REST login/ticket -> WS
// Guacamole tunnel (?ticket=) -> native instructions (key/size/clipboard).
// Terminal output is guacd-side graphics (libguac-terminal); text evidence
// uses the sshd container side channel (docker exec cat), graphics evidence
// uses instruction counts (img/copy/rect/sync).
//
// Evidence: .acceptance/guac/evidence/probe.log (PASS/FAIL each). FAIL -> exit 1.
package main

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

var (
	apiBase   = flag.String("api", "http://127.0.0.1:19990", "cockpit API base")
	adminUser = flag.String("user", "admin", "管理员用户名")
	adminPass = flag.String("pass", "e2e-strong-pass-1", "管理员口令")
	agentID   = flag.String("agent", "guac-acc-agent", "验收 agent id")

	sshHost = flag.String("ssh-host", "127.0.0.1", "容器 sshd 主机")
	sshPort = flag.Int("ssh-port", 2222, "容器 sshd 端口（口令+双格式私钥目标）")
	sshUser = flag.String("ssh-user", "accept", "容器 sshd 用户")
	sshPass = flag.String("ssh-pass", "Accept-Guac-2026", "容器 sshd 口令")

	keysDir = flag.String("keys", "", "验收密钥目录（默认 .acceptance/guac/keys）")
	cuiKey  = flag.String("host-key", "", "本机 sshd 私钥（默认 ~/.ssh/cui，只读）")
	cidUser = flag.String("host-user", "", "本机 sshd 用户（默认 $USER）")

	vncPass = flag.String("vnc-pass", "Accept-Guac-2026", "VNC 目标口令")

	evDir     = flag.String("ev", "", "证据目录（默认 .acceptance/guac/evidence）")
	only      = flag.String("s", "", "只跑名字含该子串的场景（调试用）")
	container = flag.String("container", "cockpit-acc-sshd", "sshd 目标容器名")

	guacdCtr = flag.String("guacd-container", "cockpit-acc-guacd", "guacd 容器名（S16 停机兜底用）")
)

// Behavior-neutral injection point (precedent: prod stdinPipeFn/overlayStatusSnapshot)
// - unit tests stub fatal/login retry/docker cmd/heartbeat first-instr timeouts
var (
	osExit             = os.Exit
	loginRetryWait     = 500 * time.Millisecond
	pingInterval       = 3 * time.Second
	dialFirstInstrWait = 10 * time.Second
	dockerExecCmd      = func(args ...string) ([]byte, error) {
		cmd := exec.Command("docker", append([]string{"exec", *container}, args...)...)
		return cmd.CombinedOutput()
	}
)

// sceneWanted whether the scene should run under -s filtering (empty = all)
func sceneWanted(name string) bool {
	return *only == "" || strings.Contains(name, *only)
}

// ---------- scenes ----------

// openSSHSession ticket + WS + ready; returns the session
func openSSHSession(name string, extra map[string]interface{}) *guacSession {
	p := map[string]interface{}{
		"agent_id": *agentID, "host": *sshHost, "port": *sshPort,
		"protocol": "ssh", "username": *sshUser, "password": *sshPass,
		// password always sent: for key auth guacd prefers key (ssh.c if/else);
		// required for password scenes S5-S10 (missing it broke 6 scenes once)
	}
	for k, v := range extra {
		p[k] = v
	}
	ticket, st, body := createTicket(p)
	if st != 200 {
		check(name, false, fmt.Sprintf("建票据失败 HTTP %d: %s", st, body))
		return nil
	}
	gs, err := dialGuac(ticket)
	if err != nil {
		check(name, false, fmt.Sprintf("WS 建连失败: %v", err))
		return nil
	}
	if err := gs.waitReady(15 * time.Second); err != nil {
		gs.close()
		check(name, false, fmt.Sprintf("ready 未到: %v", err))
		return nil
	}
	return gs
}

// authScenario generic auth scene: login -> marker file -> side-channel check
func authScenario(name, marker string, extra map[string]interface{}, readFile func() string) {
	if !sceneWanted(name) {
		return
	}
	gs := openSSHSession(name, extra)
	if gs == nil {
		return
	}
	defer gs.close()
	time.Sleep(1200 * time.Millisecond) // wait for the shell prompt
	gs.typeLine("echo " + marker + " > " + markerPath(marker))
	time.Sleep(1500 * time.Millisecond)
	got := readFile()
	check(name, strings.Contains(got, marker), fmt.Sprintf("远端回读=%q session=%s", got, gs.sessionID))
}

var markerDir = "/tmp"

func markerPath(m string) string { return markerDir + "/" + m + ".txt" }

func main() {
	flag.Parse()

	repo, _ := os.Getwd()
	if _, err := os.Stat("go.mod"); err != nil {
		fatal("请在仓库根目录运行（找不到 go.mod，cwd=%s）", repo)
	}
	if *keysDir == "" {
		*keysDir = filepath.Join(repo, ".acceptance/guac/keys")
	}
	if *cuiKey == "" {
		home, _ := os.UserHomeDir()
		*cuiKey = filepath.Join(home, ".ssh/cui")
	}
	if *cidUser == "" {
		*cidUser = os.Getenv("USER")
	}
	if *evDir == "" {
		*evDir = filepath.Join(repo, ".acceptance/guac/evidence")
	}
	_ = os.MkdirAll(*evDir, 0o755)
	f, err := os.Create(filepath.Join(*evDir, "probe.log"))
	if err != nil {
		fatal("证据文件创建失败: %v", err)
	}
	evFile = f
	defer evFile.Close()

	ev("=== 远控三协议协议级验收探针 %s ===", time.Now().Format(time.RFC3339))
	login()
	ev("登录成功 user=%s", *adminUser)

	sshKey := func(name string) string {
		b, err := os.ReadFile(filepath.Join(*keysDir, name))
		if err != nil {
			fatal("读私钥失败 %s: %v", name, err)
		}
		return string(b)
	}

	// ---- S1 password auth (container sshd) ----
	authScenario("S1 SSH 口令认证（accept/Accept-Guac-2026 → 127.0.0.1:2222）", "AUTH_PW_OK",
		map[string]interface{}{"password": *sshPass},
		func() string { return dockerExec("sh", "-c", fileReadCmd(markerPath("AUTH_PW_OK"))) })

	// ---- S2 ed25519 (OpenSSH new format) private key auth ----
	authScenario("S2 SSH 私钥认证 ed25519 OpenSSH 格式", "AUTH_ED_OK",
		map[string]interface{}{"private_key": sshKey("ed25519")},
		func() string { return dockerExec("sh", "-c", fileReadCmd(markerPath("AUTH_ED_OK"))) })

	// ---- S3 RSA PEM private key auth (guacd/libssh2 compatibility check) ----
	authScenario("S3 SSH 私钥认证 RSA PEM 格式", "AUTH_RSA_OK",
		map[string]interface{}{"private_key": sshKey("rsa_pem")},
		func() string { return dockerExec("sh", "-c", fileReadCmd(markerPath("AUTH_RSA_OK"))) })

	// ---- S4 real local sshd (:22, cui key, read-only) ----
	cuiKeyBody, err := os.ReadFile(*cuiKey)
	if err == nil {
		func() {
			name := "S4 本机 sshd 私钥认证（127.0.0.1:22 + " + filepath.Base(*cuiKey) + "）"
			gs := openSSHSession(name, map[string]interface{}{
				"host": "127.0.0.1", "port": 22, // explicitly local sshd (default is container 2222)
				"private_key": string(cuiKeyBody), "username": *cidUser,
			})
			if gs == nil {
				return
			}
			defer gs.close()
			// Local login shell (zsh + rc files) is far slower on first login
			// than container sh: wait 3s, send a blank line to force the prompt
			time.Sleep(3 * time.Second)
			gs.typeLine("")
			time.Sleep(500 * time.Millisecond)
			gs.typeLine("echo AUTH_CUI_OK > " + markerPath("AUTH_CUI_OK"))
			got := ""
			for i := 0; i < 4; i++ { // slow shell fallback: 2s x 4 polls
				time.Sleep(2 * time.Second)
				got = hostReadFile(markerPath("AUTH_CUI_OK"))
				if strings.Contains(got, "AUTH_CUI_OK") {
					break
				}
			}
			check(name, strings.Contains(got, "AUTH_CUI_OK"),
				fmt.Sprintf("本机回读=%q session=%s", got, gs.sessionID))
		}()
	} else {
		ev("[SKIP] S4 本机 sshd 私钥认证 — %s 不可读: %v", *cuiKey, err)
	}

	// ---- S5 size sync: size instruction -> PTY rows/cols follow ----
	func() {
		name := "S5 窗口 size 变更 → stty 行/列同步"
		if !sceneWanted(name) {
			return
		}
		gs := openSSHSession(name, nil)
		if gs == nil {
			return
		}
		defer gs.close()
		time.Sleep(1200 * time.Millisecond)
		readSize := func(tag string) (rows, cols int) {
			gs.typeLine("stty size > " + markerPath(tag))
			time.Sleep(1200 * time.Millisecond)
			out := dockerExec("sh", "-c", fileReadCmd(markerPath(tag)))
			fs := strings.Fields(out)
			if len(fs) == 2 {
				rows, _ = strconv.Atoi(fs[0])
				cols, _ = strconv.Atoi(fs[1])
			}
			return
		}
		r1, c1 := readSize("SZ_A") // initial: gateway handshake size 1280x800
		// Enlarge the window (pixels) -> rows/cols should grow
		gs.send("size", "1920", "1080", "96")
		time.Sleep(1200 * time.Millisecond)
		r2, c2 := readSize("SZ_B")
		// Restore -> should return to the initial value (deterministic)
		gs.send("size", "1280", "800", "96")
		time.Sleep(1200 * time.Millisecond)
		r3, c3 := readSize("SZ_C")
		ok := r2 > r1 && c2 > c1 && r3 == r1 && c3 == c1 && r1 > 0 && c1 > 0
		check(name, ok, fmt.Sprintf("1280x800=(%d行,%d列) → 1920x1080=(%d行,%d列) → 复原=(%d行,%d列) session=%s",
			r1, c1, r2, c2, r3, c3, gs.sessionID))
	}()

	// ---- S6 vim fullscreen program ----
	func() {
		name := "S6 vim 全屏编辑（输入穿透 + 落盘）"
		if !sceneWanted(name) {
			return
		}
		gs := openSSHSession(name, nil)
		if gs == nil {
			return
		}
		defer gs.close()
		time.Sleep(1200 * time.Millisecond)
		dockerExec("rm", "-f", markerPath("VIMTXT"))
		// The container image only ships vim.tiny (command name vi); no vim
		gs.typeLine("vi -u NONE " + markerPath("VIMTXT"))
		time.Sleep(2500 * time.Millisecond)
		gs.typeText("i") // enter insert mode
		time.Sleep(300 * time.Millisecond)
		gs.typeText("ACCEPT-VIM-FULLSCREEN-2026")
		time.Sleep(300 * time.Millisecond)
		gs.send("key", strconv.Itoa(keyEsc), "1")
		gs.send("key", strconv.Itoa(keyEsc), "0")
		time.Sleep(400 * time.Millisecond)
		gs.typeText(":wq")
		gs.send("key", strconv.Itoa(keyEnter), "1")
		gs.send("key", strconv.Itoa(keyEnter), "0")
		time.Sleep(2000 * time.Millisecond)
		got := dockerExec("sh", "-c", fileReadCmd(markerPath("VIMTXT")))
		check(name, strings.Contains(got, "ACCEPT-VIM-FULLSCREEN-2026"),
			fmt.Sprintf("vim 落盘内容=%q session=%s", got, gs.sessionID))
	}()

	// ---- S7 top fullscreen redraw (instruction stream stats) ----
	func() {
		name := "S7 top 全屏周期重绘（img/copy/sync 指令流量）"
		if !sceneWanted(name) {
			return
		}
		gs := openSSHSession(name, nil)
		if gs == nil {
			return
		}
		defer gs.close()
		time.Sleep(1500 * time.Millisecond)
		baseTotal := gs.totalOps()
		time.Sleep(2500 * time.Millisecond)
		idle := gs.totalOps() - baseTotal

		gs.typeLine("top -d 1")
		topStart := gs.totalOps()
		time.Sleep(4500 * time.Millisecond)
		topFrames := gs.totalOps() - topStart
		gs.typeText("q")

		check(name, topFrames > idle*3 && topFrames > 100,
			fmt.Sprintf("空闲 %d 条/2.5s vs top %d 条/4.5s（img=%d copy=%d rect=%d sync=%d cursor=%d）session=%s",
				idle, topFrames, gs.count("img"), gs.count("copy"), gs.count("rect"), gs.count("sync"), gs.count("cursor"), gs.sessionID))
	}()

	// ---- S8 clipboard: browser -> remote ----
	func() {
		name := "S8 剪贴板 浏览器→远端（clipboard 指令 + Ctrl+Shift+V）"
		if !sceneWanted(name) {
			return
		}
		gs := openSSHSession(name, nil)
		if gs == nil {
			return
		}
		defer gs.close()
		time.Sleep(1200 * time.Millisecond)
		gs.typeLine("read CL; echo GOT:$CL > " + markerPath("CLIP_IN"))
		time.Sleep(1500 * time.Millisecond)
		paste := func(round string) bool {
			// The client->server clipboard instruction is clipboard,<idx>,<mimetype>;
			// (__guac_handle_clipboard atoi's argv[0] for the stream number - the
			// first arg is NOT the mimetype!) data flows via blob,<idx>,<b64>; and
			// end,<idx>;. Append a trailing newline: the remote read blocks per
			// line and copied text already carries \n; without one read never returns
			gs.send("clipboard", "7", "text/plain")
			gs.send("blob", "7", base64.StdEncoding.EncodeToString([]byte("PROBE-PASTE-2026\n")))
			gs.send("end", "7")
			time.Sleep(500 * time.Millisecond)
			dockerExec("rm", "-f", markerPath("CLIP_IN"))
			switch round {
			case "right-click":
				// terminal.c:1715 right/middle button release pastes (official path)
				gs.send("mouse", "200", "100", "4")
				time.Sleep(80 * time.Millisecond)
				gs.send("mouse", "200", "100", "0")
			case "ctrl-V":
				// terminal.c:1522 paste key is uppercase V(0x56)+Ctrl (not v+Ctrl+Shift)
				for _, ks := range []struct {
					sym  int
					down bool
				}{{keyCtrlL, true}, {0x56, true}, {0x56, false}, {keyCtrlL, false}} {
					gs.send("key", strconv.Itoa(ks.sym), map[bool]string{true: "1", false: "0"}[ks.down])
					time.Sleep(80 * time.Millisecond)
				}
			}
			for i := 0; i < 4; i++ {
				time.Sleep(1 * time.Second)
				if strings.Contains(dockerExec("sh", "-c", fileReadCmd(markerPath("CLIP_IN"))), "PROBE-PASTE-2026") {
					return true
				}
			}
			return false
		}
		ok := paste("right-click") || paste("ctrl-V")
		check(name, ok,
			fmt.Sprintf("右键/大写V+Ctrl 两轮粘贴，远端 read 到标记=%v session=%s", ok, gs.sessionID))
	}()

	// ---- S9 clipboard: remote -> browser (drag-select auto copy -> clipboard) ----
	func() {
		name := "S9 剪贴板 远端→浏览器（拖选复制 → clipboard 指令）"
		if !sceneWanted(name) {
			return
		}
		gs := openSSHSession(name, nil)
		if gs == nil {
			return
		}
		defer gs.close()
		time.Sleep(1500 * time.Millisecond)
		gs.typeLine("echo CLIP_FROM_REMOTE_2026")
		time.Sleep(1200 * time.Millisecond) // wait for output to render on screen
		// guacamole-server 1.5.5 has no OSC52 (zero hits in source); the official
		// remote->browser path is terminal drag-select: on release the selection
		// is copied as a whole and a clipboard instruction is sent (select.c).
		// Drag across many lines; single-row y on a blank line yields empty blob
		gs.send("mouse", "8", "5", "1") // press at top-left
		time.Sleep(120 * time.Millisecond)
		gs.send("mouse", "300", "120", "1") // drag midway (selection grows per cell)
		time.Sleep(120 * time.Millisecond)
		gs.send("mouse", "600", "350", "1") // drag to bottom-right (left held)
		time.Sleep(120 * time.Millisecond)
		gs.send("mouse", "600", "350", "0") // release -> copy
		got, ok := gs.waitClipboardData(6 * time.Second)
		if !ok {
			check(name, false, fmt.Sprintf("6s 内未收到完整 clipboard 流（clipboard=%d blob=%d end=%d）",
				gs.count("clipboard"), gs.count("blob"), gs.count("end")))
			return
		}
		check(name, strings.Contains(got, "CLIP_FROM_REMOTE_2026"),
			fmt.Sprintf("clipboard 流载荷=%q（选中行文本；clipboard=%d blob=%d end=%d）session=%s",
				got, gs.count("clipboard"), gs.count("blob"), gs.count("end"), gs.sessionID))
	}()

	// ---- S10 recording collection + playback stream ----
	var recSessionID string
	func() {
		name := "S10 .guac 录制落盘收集 + /recordings 列表 + cast 回放"
		if !sceneWanted(name) {
			return
		}
		gs := openSSHSession(name, nil)
		if gs == nil {
			return
		}
		recSessionID = gs.sessionID
		defer gs.close()
		time.Sleep(1200 * time.Millisecond)
		for i := 0; i < 3; i++ {
			gs.typeLine("echo GUAC_REC_PROBE_" + strconv.Itoa(i))
			time.Sleep(400 * time.Millisecond)
		}
		time.Sleep(1500 * time.Millisecond)
		gs.close() // triggers closeGuacamoleSession -> collectGuacRecording

		// Wait for DB metadata to settle (duration/size backfill)
		var entry map[string]interface{}
		for i := 0; i < 20; i++ {
			st, body := api("GET", "/api/recordings", nil)
			if st == 200 {
				var r struct {
					Data []map[string]interface{} `json:"data"`
				}
				if json.Unmarshal(body, &r) == nil {
					for _, e := range r.Data {
						if fmt.Sprint(e["sessionId"]) == recSessionID {
							entry = e
							break
						}
					}
				}
			}
			if entry != nil {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if entry == nil {
			check(name, false, "录制元数据未出现在 /api/recordings（session="+recSessionID+"）")
			return
		}
		dur, _ := entry["durationMs"].(float64)
		if dur == 0 { // not settled yet, wait one more round
			time.Sleep(2 * time.Second)
			if st, body := api("GET", "/api/recordings", nil); st == 200 {
				var r struct {
					Data []map[string]interface{} `json:"data"`
				}
				if json.Unmarshal(body, &r) == nil {
					for _, e := range r.Data {
						if fmt.Sprint(e["sessionId"]) == recSessionID {
							entry = e
						}
					}
				}
			}
			dur, _ = entry["durationMs"].(float64)
		}
		// cast stream fetch
		st, body := api("GET", "/api/recordings/"+recSessionID+"/cast", nil)
		castOK := st == 200 && len(body) > 0 && dur > 0
		_ = os.WriteFile(filepath.Join(*evDir, recSessionID+".guac"), body, 0o644)
		check(name, castOK,
			fmt.Sprintf("meta=%s cast HTTP=%d bytes=%d durationMs=%.0f（证据已存 evidence/%s.guac）", marshalShort(entry), st, len(body), dur, recSessionID))
	}()

	// ---- S11 audit chain ----
	func() {
		name := "S11 远控审计（remote_start/remote_end 落账、凭据不泄漏）"
		if !sceneWanted(name) {
			return
		}
		if recSessionID == "" {
			check(name, false, "S10 未取得会话 ID，审计断言跳过前提不成立")
			return
		}
		time.Sleep(1200 * time.Millisecond) // wait for remote_end to be written
		st, body := api("GET", "/api/admin/audit/logs?action=remote_start&page_size=100", nil)
		if st != 200 {
			check(name, false, fmt.Sprintf("audit logs HTTP %d", st))
			return
		}
		startHas := strings.Contains(string(body), recSessionID)
		st2, body2 := api("GET", "/api/admin/audit/logs?action=remote_end&page_size=100", nil)
		endHas := st2 == 200 && strings.Contains(string(body2), recSessionID)
		// Credential leak scan (both audit response bodies)
		leak := strings.Contains(string(body), *sshPass) || strings.Contains(string(body2), *sshPass) ||
			strings.Contains(string(body), "PRIVATE KEY") || strings.Contains(string(body2), "PRIVATE KEY")
		st3, _ := api("GET", "/api/admin/audit/logs?action=remote_start&status=failure&page_size=100", nil)
		_ = st3
		check(name, startHas && endHas && !leak,
			fmt.Sprintf("remote_start 含会话=%v remote_end 含会话=%v 口令/私钥泄漏=%v session=%s", startHas, endHas, leak, recSessionID))
		ev("      审计样本（remote_start 首条含 details）: %s", auditSample())
	}()

	// ---- S12 egress policy refusal ----
	func() {
		name := "S12 出口策略：allow-list 外目标 403 + failure 审计"
		if !sceneWanted(name) {
			return
		}
		_, st, body := createTicket(map[string]interface{}{
			"agent_id": *agentID, "host": "203.0.113.10", "port": 22,
			"protocol": "ssh", "username": "x", "password": "y",
		})
		denied := st == 403
		time.Sleep(800 * time.Millisecond)
		st2, body2 := api("GET", "/api/admin/audit/logs?action=remote_start&status=failure&page_size=20", nil)
		audited := st2 == 200 && strings.Contains(string(body2), "203.0.113.10")
		check(name, denied && audited, fmt.Sprintf("HTTP=%d body=%q failure审计含目标=%v", st, truncate(body, 120), audited))
	}()

	// ---- S13 VNC (container Xvnc + xterm) ----
	func() {
		name := "S13 VNC 链路（Xvnc:5900 口令认证 + 图形指令流）"
		if !sceneWanted(name) {
			return
		}
		ticket, st, body := createTicket(map[string]interface{}{
			"agent_id": *agentID, "host": "127.0.0.1", "port": 5900,
			"protocol": "vnc", "password": *vncPass, "width": 1280, "height": 800,
		})
		if st != 200 {
			check(name, false, fmt.Sprintf("建票据 HTTP %d: %s", st, body))
			return
		}
		gs, err := dialGuac(ticket)
		if err != nil {
			check(name, false, fmt.Sprintf("WS: %v", err))
			return
		}
		defer gs.close()
		if err := gs.waitReady(15 * time.Second); err != nil {
			check(name, false, fmt.Sprintf("ready: %v", err))
			return
		}
		time.Sleep(2500 * time.Millisecond) // wait for the first frame (static: img only)
		draw := gs.count("img") + gs.count("copy") + gs.count("rect")
		// A static desktop has no dirty rects (img=2 first frames only); create
		// activity two ways: 1) keyboard: click the xterm center for focus first
		gs.send("mouse", "350", "300", "1")
		time.Sleep(120 * time.Millisecond)
		gs.send("mouse", "350", "300", "0")
		time.Sleep(300 * time.Millisecond)
		gs.typeText("vnc-probe-2026-activity")
		gs.send("key", strconv.Itoa(keyEnter), "1")
		gs.send("key", strconv.Itoa(keyEnter), "0")
		// 2) side channel: inject output straight into the xterm bash tty (pure
		// server-side screen change, focus-free, tests the VNC delta path itself)
		dockerExec("sh", "-c", "for d in /proc/[0-9]*; do [ \"$(cat $d/cmdline 2>/dev/null | tr -d '\\000')\" = bash ] && echo VNC_SIDECAR_ACTIVITY >> $d/fd/1; done")
		time.Sleep(2500 * time.Millisecond)
		draw2 := gs.count("img") + gs.count("copy") + gs.count("rect")
		check(name, draw2 > 10 && draw2 > draw,
			fmt.Sprintf("打字前 img+copy+rect=%d 打字后=%d（img=%d copy=%d rect=%d sync=%d）session=%s",
				draw, draw2, gs.count("img"), gs.count("copy"), gs.count("rect"), gs.count("sync"), gs.sessionID))
	}()

	// ---- S14 RDP (container xrdp, best effort) ----
	func() {
		name := "S14 RDP 链路（xrdp:3389）"
		if !sceneWanted(name) {
			return
		}
		ticket, st, body := createTicket(map[string]interface{}{
			"agent_id": *agentID, "host": "127.0.0.1", "port": 3389,
			"protocol": "rdp", "username": *sshUser, "password": *sshPass,
			"width": 1280, "height": 800,
		})
		if st != 200 {
			check(name, false, fmt.Sprintf("建票据 HTTP %d: %s", st, body))
			return
		}
		gs, err := dialGuac(ticket)
		if err != nil {
			check(name, false, fmt.Sprintf("WS: %v", err))
			return
		}
		defer gs.close()
		if err := gs.waitReady(20 * time.Second); err != nil {
			check(name, false, fmt.Sprintf("ready 未到（xrdp 容器尽力而为）: %v", err))
			return
		}
		time.Sleep(2500 * time.Millisecond)
		draw := gs.count("img") + gs.count("copy") + gs.count("rect")
		// Same as S13: login screen/static desktop frames are few, type to create delta
		gs.typeText("rdp-probe-2026")
		gs.send("key", strconv.Itoa(keyEnter), "1")
		gs.send("key", strconv.Itoa(keyEnter), "0")
		time.Sleep(2500 * time.Millisecond)
		draw2 := gs.count("img") + gs.count("copy") + gs.count("rect")
		check(name, draw2 > 5 && draw2 > draw,
			fmt.Sprintf("打字前 img+copy+rect=%d 打字后=%d（img=%d copy=%d rect=%d sync=%d）session=%s",
				draw, draw2, gs.count("img"), gs.count("copy"), gs.count("rect"), gs.count("sync"), gs.sessionID))
	}()

	// ---- S15 built-in terminal fallback (no guacd: agent direct SSH) ----
	func() {
		name := "S15 内置终端（经 Agent）兜底链路（guacd 无关）"
		if !sceneWanted(name) {
			return
		}
		ticket, st, body := createTicket(map[string]interface{}{
			"agent_id": *agentID, "host": *sshHost, "port": *sshPort,
			"protocol": "ssh", "username": *sshUser, "password": *sshPass,
		})
		if st != 200 {
			check(name, false, fmt.Sprintf("建票据 HTTP %d: %s", st, body))
			return
		}
		d := &websocket.Dialer{Subprotocols: []string{ticket}, HandshakeTimeout: 15 * time.Second}
		ws2, _, err := d.Dial(wsBase()+"/api/remote/terminal", nil)
		if err != nil {
			check(name, false, fmt.Sprintf("terminal WS（subprotocol 票据）: %v", err))
			return
		}
		defer ws2.Close()
		// connect frame
		ws2.SetReadDeadline(time.Now().Add(15 * time.Second))
		_, msg, err := ws2.ReadMessage()
		if err != nil {
			check(name, false, fmt.Sprintf("首帧: %v", err))
			return
		}
		if !strings.Contains(string(msg), `"connect"`) {
			check(name, false, "首帧非 connect: "+string(msg))
			return
		}
		dockerExec("rm", "-f", markerPath("FB"))
		_ = ws2.WriteJSON(map[string]string{"type": "input", "data": "echo FALLBACK_OK > " + markerPath("FB") + "\n"})
		gotData := false
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			ws2.SetReadDeadline(time.Now().Add(2 * time.Second))
			_, msg, err := ws2.ReadMessage()
			if err != nil {
				break
			}
			if strings.Contains(string(msg), `"data"`) {
				gotData = true
			}
		}
		time.Sleep(1000 * time.Millisecond)
		out := dockerExec("sh", "-c", fileReadCmd(markerPath("FB")))
		check(name, strings.Contains(out, "FALLBACK_OK") && gotData,
			fmt.Sprintf("终端回显=%v 远端落盘=%q", gotData, out))
	}()

	// ---- S16 guacd down fallback (guac entry fails, built-in terminal fine) ----
	func() {
		name := "S16 guacd 停机兜底（guac WS 失败、内置终端仍可用）"
		// Stop guacd (acceptance-owned container, restored before the end). The
		// container name is overridable: parallel/isolated instances have their
		// own guacd; stopping the wrong one voids this scene (2026-10-02 lesson)
		if out, err := exec.Command("docker", "stop", *guacdCtr).CombinedOutput(); err != nil {
			check(name, false, fmt.Sprintf("docker stop %s 失败: %v %s", *guacdCtr, err, out))
			return
		}
		defer func() {
			if out, err := exec.Command("docker", "start", *guacdCtr).CombinedOutput(); err != nil {
				ev("[FATAL] guacd 容器恢复失败（后续 CDP 阶段需手动 start）: %v %s", err, out)
			} else {
				ev("      guacd 容器已恢复（docker start）")
			}
		}()

		// 1) guac entry: the ticket can be created (tickets are guacd-independent)
		//    but the WS tunnel must fail (gateway dial 127.0.0.1:4822 refused)
		time.Sleep(500 * time.Millisecond) // wait for the listen socket to release
		ticket, st, body := createTicket(map[string]interface{}{
			"agent_id": *agentID, "host": *sshHost, "port": *sshPort,
			"protocol": "ssh", "username": *sshUser, "password": *sshPass,
		})
		guacFail := false
		guacDetail := ""
		if st == 200 && ticket != "" {
			gs2, err := dialGuac(ticket)
			if err != nil {
				guacFail, guacDetail = true, fmt.Sprintf("WS 拒连: %v", err)
			} else {
				// gateway select write fails -> WS closes (no ready = fallback works)
				if err := gs2.waitReady(5 * time.Second); err != nil {
					guacFail, guacDetail = true, fmt.Sprintf("无 ready: %v", err)
				}
				gs2.close()
			}
		} else {
			guacFail, guacDetail = true, fmt.Sprintf("HTTP %d %s（票据侧）", st, truncate(body, 80))
		}

		// 2) built-in terminal (agent direct SSH): unaffected by guacd being down
		termOK := false
		termDetail := ""
		if st, _, _ := createTicket(map[string]interface{}{
			"agent_id": *agentID, "host": *sshHost, "port": *sshPort,
			"protocol": "ssh", "username": *sshUser, "password": *sshPass,
		}); true {
			// reuse S15's connection approach: terminal WS uses its own ticket
			t2, st2, b2 := createTicket(map[string]interface{}{
				"agent_id": *agentID, "host": *sshHost, "port": *sshPort,
				"protocol": "ssh", "username": *sshUser, "password": *sshPass,
			})
			_ = st
			if st2 != 200 {
				termDetail = fmt.Sprintf("terminal 票据 HTTP %d: %s", st2, truncate(b2, 80))
			} else {
				d := &websocket.Dialer{Subprotocols: []string{t2}, HandshakeTimeout: 15 * time.Second}
				ws2, _, err := d.Dial(wsBase()+"/api/remote/terminal", nil)
				if err != nil {
					termDetail = fmt.Sprintf("terminal WS: %v", err)
				} else {
					ws2.SetReadDeadline(time.Now().Add(15 * time.Second))
					_, msg, err := ws2.ReadMessage()
					if err == nil && strings.Contains(string(msg), "\"connect\"") {
						termOK = true
						termDetail = "connect 帧到达"
					} else if err != nil {
						termDetail = fmt.Sprintf("首帧: %v", err)
					} else {
						termDetail = "首帧非 connect: " + truncate(string(msg), 80)
					}
					ws2.Close()
				}
			}
		}
		check(name, guacFail && termOK,
			fmt.Sprintf("guac 入口失败=%v（%s）；内置终端可用=%v（%s）", guacFail, guacDetail, termOK, termDetail))
	}()

	ev("=== 汇总：PASS=%d FAIL=%d（%s） ===", passes, fails, time.Now().Format(time.RFC3339))
	if fails > 0 {
		os.Exit(1)
	}
}
