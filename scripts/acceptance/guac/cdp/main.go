// Browser-side real-machine acceptance (CDP) for the three remote protocols (Guacamole SSH/RDP/VNC).
//
// The protocol-level probe (scripts/acceptance/guac/probe) already covered the guacd gateway
// command flow; this script verifies the full Web UI chain: a real Chrome (chromedp/headless-shell
// container) driven by a hand-written CDP protocol client (no chromedp library; gorilla/websocket + stdlib) —
//
//	C1 login → C2 Workbench SSH Tab (detector remote-services data source)
//	→ C3 GuacamoleModal SSH private-key connect + terminal typing + top fullscreen
//	→ C4 .guac recording Web playback (GuacPlayer)
//	→ C5/C6 VNC/RDP connect → C7 built-in terminal (via Agent) fallback entry.
//
// Screenshot PNGs + assertion logs land in .acceptance/guac/evidence/ (cdp.log / cdp-*.png).
// Any FAIL → exit 1.
package main

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var (
	webBase   = flag.String("web", "http://127.0.0.1:19990", "cockpit web 基址（server 静态托管）")
	cdpBase   = flag.String("cdp", "http://127.0.0.1:9224", "Chrome DevTools HTTP 基址")
	adminUser = flag.String("user", "admin", "管理员用户名")
	adminPass = flag.String("pass", "e2e-strong-pass-1", "管理员口令")
	hostKey   = flag.String("host-key", "", "本机 sshd 私钥（默认 ~/.ssh/cui，只读）")
	hostUser  = flag.String("host-user", "", "本机 sshd 用户（默认 $USER）")
	evDir     = flag.String("ev", "", "证据目录（默认 .acceptance/guac/evidence）")
)

var (
	evFile *os.File
	evMu   sync.Mutex
	passes int
	fails  int
)

func ev(format string, args ...interface{}) {
	evMu.Lock()
	defer evMu.Unlock()
	line := fmt.Sprintf(format, args...)
	fmt.Println(line)
	if evFile != nil {
		fmt.Fprintf(evFile, "%s\n", line)
	}
}

func check(name string, ok bool, detail string) {
	status := "PASS"
	if !ok {
		status = "FAIL"
		fails++
	} else {
		passes++
	}
	ev("[%s] %s — %s", status, name, detail)
}

// Behavior-neutral injection points (precedent: guac/probe osExit, traefik/probe osExit, logs/probe
// systemdRunCmd) — fatal exit and the call wait cap cover their branches via injected stubs in unit
// tests; defaults are the original behavior
var (
	osExit = os.Exit
	// callWait per-request wait cap (30s on real machines; shortened in tests to cover the timeout branch)
	callWait = 30 * time.Second
)

func fatal(format string, args ...interface{}) {
	ev("[FATAL] "+format, args...)
	osExit(2)
}

// ---------- CDP client (hand-written, for this acceptance only) ----------

type cdpErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type cdpMsg struct {
	ID     int             `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *cdpErr         `json:"error,omitempty"`
}

type cdp struct {
	ws      *websocket.Conn
	mu      sync.Mutex
	nextID  int
	pending map[int]chan cdpMsg
}

// newTab opens an about:blank tab via HTTP /json/new and attaches to its WS debug endpoint.
// Must use PUT (newer Chrome rejects GET /json/new). Returns the cdp and tab id (closed at cleanup).
func newTab(base string) (*cdp, string, error) {
	resp, err := httpPutJSON(base + "/json/new?about:blank")
	if err != nil {
		return nil, "", fmt.Errorf("json/new: %v", err)
	}
	wsURL, _ := resp["webSocketDebuggerUrl"].(string)
	tabID, _ := resp["id"].(string)
	ws, _, err := websocket.DefaultDialer.Dial(strings.Replace(wsURL, "localhost", "127.0.0.1", 1), nil)
	if err != nil {
		return nil, tabID, fmt.Errorf("dial devtools ws: %v", err)
	}
	c := &cdp{ws: ws, pending: map[int]chan cdpMsg{}}
	go c.readLoop()
	if _, err := c.call("Page.enable", nil); err != nil {
		return nil, tabID, err
	}
	// clear cache + kill bounce (after a dist rebuild the stale bundle hits disk cache and old code runs wholesale)
	_, _ = c.call("Network.enable", nil)
	_, _ = c.call("Network.clearBrowserCache", nil)
	_, _ = c.call("Network.setCacheDisabled", map[string]interface{}{"cacheDisabled": true})
	return c, tabID, nil
}

// closeTab closes the tab (stops tab pileup across runs from dragging down headless rendering)
func closeTab(base, tabID string) {
	req, _ := http.NewRequest(http.MethodGet, base+"/json/close/"+tabID, nil)
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

// closeAllTabs clears all leftover tabs (a previous FAIL exits via os.Exit and skips deferred closes;
// headless-shell rendering freezes with many tabs — the source of blank pages/screenshot timeouts)
func closeAllTabs(base string) {
	resp, err := http.Get(base + "/json/list")
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var tabs []struct {
		ID string `json:"id"`
	}
	if json.NewDecoder(resp.Body).Decode(&tabs) != nil {
		return
	}
	for _, t := range tabs {
		closeTab(base, t.ID)
	}
}

func httpPutJSON(url string) (map[string]interface{}, error) {
	req, _ := http.NewRequest(http.MethodPut, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var m map[string]interface{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("bad response %q: %v", truncate(string(b), 120), err)
	}
	return m, nil
}

func (c *cdp) readLoop() {
	for {
		_, data, err := c.ws.ReadMessage()
		if err != nil {
			return
		}
		var m cdpMsg
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if m.ID != 0 {
			c.mu.Lock()
			ch := c.pending[m.ID]
			delete(c.pending, m.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		}
		// events (Page.loadEventFired etc.) are not subscribed — load readiness polls readyState
	}
}

func (c *cdp) call(method string, params map[string]interface{}) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan cdpMsg, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	if err := c.ws.WriteJSON(cdpMsg{ID: id, Method: method, Params: raw(params)}); err != nil {
		return nil, err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		return m.Result, nil
	case <-time.After(callWait):
		return nil, fmt.Errorf("%s: timeout", method)
	}
}

func raw(v map[string]interface{}) json.RawMessage {
	if v == nil {
		return json.RawMessage("{}")
	}
	b, _ := json.Marshal(v)
	return b
}

// eval runs JS and returns the string value (returnByValue); returns an error on JS exception
func (c *cdp) eval(expr string) (string, error) {
	res, err := c.call("Runtime.evaluate", map[string]interface{}{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  true,
	})
	if err != nil {
		return "", err
	}
	var r struct {
		Result struct {
			Value interface{} `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(res, &r); err != nil {
		return "", err
	}
	if r.ExceptionDetails != nil {
		return "", fmt.Errorf("js exception: %s", r.ExceptionDetails.Text)
	}
	if r.Result.Value == nil {
		return "", nil
	}
	// bool → "true"/"false" (waitJS equality check), string as-is, numbers via Sprint
	return fmt.Sprintf("%v", r.Result.Value), nil
}

// waitJS polls until the JS expression evaluates true
func (c *cdp) waitJS(expr string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if v, err := c.eval(expr); err == nil && v == "true" {
			return true
		}
		time.Sleep(400 * time.Millisecond)
	}
	return false
}

func (c *cdp) navigate(url string) {
	if _, err := c.call("Page.navigate", map[string]interface{}{"url": url}); err != nil {
		fatal("navigate %s: %v", url, err)
	}
	c.waitJS("document.readyState==='complete'", 15*time.Second)
	time.Sleep(900 * time.Millisecond) // wait for React mount
}

func (c *cdp) screenshot(name string) {
	res, err := c.call("Page.captureScreenshot", map[string]interface{}{"format": "png"})
	if err != nil {
		ev("[WARN] 截图 %s 失败: %v", name, err)
		return
	}
	var r struct {
		Data string `json:"data"`
	}
	if json.Unmarshal(res, &r) != nil || r.Data == "" {
		ev("[WARN] 截图 %s 为空", name)
		return
	}
	b, err := base64.StdEncoding.DecodeString(r.Data)
	if err != nil {
		ev("[WARN] 截图 %s 解码失败: %v", name, err)
		return
	}
	path := filepath.Join(*evDir, name)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		ev("[WARN] 截图 %s 写入失败: %v", name, err)
		return
	}
	ev("      证据截图: evidence/%s (%d bytes)", name, len(b))
}

// typeKey single key: keyDown (printable chars carry text so Chrome dispatches keypress) + keyUp
func (c *cdp) typeKey(key, text string, vk int) {
	params := map[string]interface{}{"type": "keyDown", "key": key, "windowsVirtualKeyCode": vk}
	if text != "" {
		params["text"] = text
	}
	if _, err := c.call("Input.dispatchKeyEvent", params); err != nil {
		ev("[WARN] keyDown %q: %v", key, err)
	}
	if _, err := c.call("Input.dispatchKeyEvent", map[string]interface{}{"type": "keyUp", "key": key, "windowsVirtualKeyCode": vk}); err != nil {
		ev("[WARN] keyUp %q: %v", key, err)
	}
}

// typeText per-character real keyboard events (guacamole-common-js keyboard listens on
// keydown/keypress and CDP trusted events pass both; used for the Guacamole terminal and xterm)
func (c *cdp) typeText(s string) {
	for _, r := range s {
		switch r {
		case '\n':
			c.typeKey("Enter", "\r", 13)
		case ' ':
			c.typeKey(" ", " ", 32)
		default:
			c.typeKey(string(r), string(r), 0)
		}
		time.Sleep(6 * time.Millisecond)
	}
}

func (c *cdp) pressEnter() { c.typeKey("Enter", "\r", 13) }

// evalWrap wraps a JS snippet into an immediately-invoked form returning a string (value embedded JSON-encoded)
func jsStr(s string) string { b, _ := json.Marshal(s); return string(b) }

// fillReact sets the value via the native setter and dispatches an input event (antd Form controlled-component path)
func (c *cdp) fill(selector, value string) bool {
	expr := fmt.Sprintf(`(()=>{const el=document.querySelector(%s);if(!el)return 'NOEL';
const proto=el.tagName==='TEXTAREA'?HTMLTextAreaElement.prototype:HTMLInputElement.prototype;
Object.getOwnPropertyDescriptor(proto,'value').set.call(el,%s);
el.dispatchEvent(new Event('input',{bubbles:true}));return 'OK'})()`,
		jsStr(selector), jsStr(value))
	v, err := c.eval(expr)
	if err != nil {
		ev("[WARN] fill %s: %v", selector, err)
		return false
	}
	if v != "OK" {
		ev("[WARN] fill %s: %s", selector, v)
		return false
	}
	return true
}

// clickBtnByText finds the button whose text matches and clicks it. All whitespace is stripped
// from both sides before comparing (JSX text and antd two-char button spacing introduce diffs)
func (c *cdp) clickBtnByText(text string) bool {
	norm := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, text)
	expr := fmt.Sprintf(`(()=>{const b=[...document.querySelectorAll('button')].find(b=>b.textContent.replace(/\s+/g,'')===%s);if(!b)return 'NOBTN';b.click();return 'OK'})()`, jsStr(norm))
	v, _ := c.eval(expr)
	if v != "OK" {
		ev("[WARN] click button %q: %s", text, v)
		return false
	}
	return true
}

// clickSel clicks the first element matched by the selector
func (c *cdp) clickSel(selector string) bool {
	expr := fmt.Sprintf(`(()=>{const el=document.querySelector(%s);if(!el)return 'NOEL';el.click();return 'OK'})()`, jsStr(selector))
	v, _ := c.eval(expr)
	if v != "OK" {
		ev("[WARN] click %s: %s", selector, v)
		return false
	}
	return true
}

// closeModal closes the antd Modal (top-right close button) and waits for DOM removal
func (c *cdp) closeModal() {
	c.clickSel(".ant-modal-close")
	c.waitJS("!document.querySelector('.ant-modal')", 5*time.Second)
	time.Sleep(600 * time.Millisecond)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// ---------- scenarios ----------

func main() {
	flag.Parse()

	if _, err := os.Stat("go.mod"); err != nil {
		fatal("请在仓库根目录运行（找不到 go.mod）")
	}
	repo, _ := os.Getwd()
	if *evDir == "" {
		*evDir = filepath.Join(repo, ".acceptance/guac/evidence")
	}
	_ = os.MkdirAll(*evDir, 0o755)
	f, err := os.Create(filepath.Join(*evDir, "cdp.log"))
	if err != nil {
		fatal("证据文件创建失败: %v", err)
	}
	evFile = f
	defer evFile.Close()

	home, _ := os.UserHomeDir()
	if *hostKey == "" {
		*hostKey = filepath.Join(home, ".ssh/cui")
	}
	if *hostUser == "" {
		*hostUser = os.Getenv("USER")
	}
	keyBody, err := os.ReadFile(*hostKey)
	if err != nil {
		fatal("读私钥 %s 失败: %v", *hostKey, err)
	}

	ev("=== 远控三协议浏览器侧（CDP）验收 %s ===", time.Now().Format(time.RFC3339))
	ev("Chrome CDP: %s  Web: %s  私钥: %s（只读）  SSH 目标: 127.0.0.1:22 user=%s",
		*cdpBase, *webBase, *hostKey, *hostUser)

	closeAllTabs(*cdpBase)
	c, tabID, err := newTab(*cdpBase)
	if err != nil {
		fatal("CDP 连接失败（chrome 容器是否起在 9224？）: %v", err)
	}
	defer closeTab(*cdpBase, tabID)

	markerPath := "/tmp/cdp_ui_ssh.txt"
	_ = os.Remove(markerPath)

	// ---- C1 login ----
	func() {
		name := "C1 Web 登录（admin → Dashboard）"
		c.navigate(*webBase + "/login")
		if !c.waitJS(`!!document.querySelector('input[placeholder="用户名"]')`, 10*time.Second) {
			href, _ := c.eval("location.href")
			rs, _ := c.eval("document.readyState")
			body, _ := c.eval("document.body.innerText")
			inputs, _ := c.eval(`[...document.querySelectorAll('input')].map(i=>i.placeholder||'(no-ph)').join('|')`)
			check(name, false, fmt.Sprintf("登录表单未出现 url=%q readyState=%q inputs=%q body=%q",
				href, rs, inputs, truncate(body, 200)))
			fatal("登录页不可用，后续场景无从谈起")
		}
		c.fill(`input[placeholder="用户名"]`, *adminUser)
		c.fill(`input[placeholder="密码"]`, *adminPass)
		c.clickSel(".login-button")
		ok := c.waitJS(`!location.pathname.includes('login')`, 12*time.Second)
		if !ok {
			href, _ := c.eval("location.href")
			body, _ := c.eval("document.body.innerText")
			ev("[dbg] 登录未跳转 url=%q body=%q", href, truncate(body, 250))
		}
		if ok {
			c.screenshot("cdp-01-login.png")
		}
		check(name, ok, "登录成功跳转 Dashboard（截图 cdp-01-login.png）")
	}()

	// ---- C2 Workbench SSH Tab: detector remote-services data reaching the UI ----
	func() {
		name := "C2 Workbench SSH Tab（remote-services 探测数据进 UI）"
		c.navigate(*webBase + "/workbench")
		// wait for the agent list to render (guac-acc-agent online)
		if !c.waitJS(`document.body.innerText.includes('guac-acc-agent')`, 15*time.Second) {
			check(name, false, "agent 列表未出现 guac-acc-agent")
			return
		}
		// switch to the SSH Tab (clicking the top button group attempts a connect right away; use the Tabs tab to inspect the panel)
		c.eval(`[...document.querySelectorAll('.ant-tabs-tab')].find(t=>t.textContent.includes('SSH'))?.click()`)
		if !c.waitJS(`document.body.innerText.includes('SSH 连接')`, 8*time.Second) {
			check(name, false, "SSH Tab 面板（ConnectionPanel）未出现")
			return
		}
		time.Sleep(800 * time.Millisecond)
		txt, _ := c.eval(`document.querySelector('.ant-tabs-content')?.innerText || document.body.innerText`)
		hasTarget := strings.Contains(txt, "127.0.0.1") && strings.Contains(txt, "22")
		hasFallback := strings.Contains(txt, "内置终端（经 Agent）")
		c.screenshot("cdp-02-workbench-ssh-tab.png")
		check(name, hasTarget && hasFallback,
			fmt.Sprintf("面板=%q（host 127.0.0.1:22 来自 agent detector 端口探测；兜底入口按钮=%v）", truncate(txt, 200), hasFallback))
	}()

	// ---- C3 GuacamoleModal SSH: private-key connect + terminal typing + top fullscreen ----
	func() {
		name := "C3 SSH 私钥建连 + 终端打字（GuacamoleModal → guacd → 本机 sshd）"
		c.eval(`[...document.querySelectorAll('.ant-tabs-tab')].find(t=>t.textContent.includes('SSH'))?.click()`)
		if !c.waitJS(`document.body.innerText.includes('SSH 连接')`, 8*time.Second) {
			check(name, false, "SSH Tab 未就绪")
			return
		}
		c.clickBtnByText("打开 SSH")
		if !c.waitJS(`!!document.querySelector('input[placeholder="root"]')`, 8*time.Second) {
			check(name, false, "凭据表单未出现（GuacamoleModal）")
			return
		}
		c.screenshot("cdp-03a-guac-ssh-form.png")
		c.fill(`input[placeholder="root"]`, *hostUser)
		c.fill(`textarea[placeholder^="(可选) -----BEGIN"]`, string(keyBody))
		c.clickBtnByText("连接")
		connected := c.waitJS(`!!document.querySelector('.ant-modal canvas')`, 25*time.Second)
		if !connected {
			txt, _ := c.eval("document.body.innerText")
			check(name, false, "canvas 未出现（连接失败）："+truncate(txt, 200))
			c.closeModal()
			return
		}
		time.Sleep(4500 * time.Millisecond) // first login to local zsh is slow (same probe S4 finding)
		c.screenshot("cdp-03b-guac-ssh-connected.png")
		c.clickSel(".ant-modal canvas") // focus the display (keyboard binding)
		time.Sleep(300 * time.Millisecond)
		c.typeText("echo CDP-UI-SSH-OK > " + markerPath)
		c.pressEnter()
		got := ""
		for i := 0; i < 5; i++ { // polling fallback for slow shells
			time.Sleep(2 * time.Second)
			b, err := os.ReadFile(markerPath)
			if err == nil {
				got = strings.TrimSpace(string(b))
				if got == "CDP-UI-SSH-OK" {
					break
				}
			}
		}
		check(name, got == "CDP-UI-SSH-OK",
			fmt.Sprintf("终端打字 → 本机落盘回读=%q（UI→guacamole-common-js→guacd→sshd 全链）", got))

		// top fullscreen redraw (terminal rendering evidence)
		c.typeText("top -d 1")
		c.pressEnter()
		time.Sleep(6 * time.Second)
		c.screenshot("cdp-04-guac-ssh-top.png")
		c.typeText("q")
		time.Sleep(600 * time.Millisecond)
		c.closeModal() // triggers disconnect → guacd recording finalize (C4 material)
		time.Sleep(2500 * time.Millisecond)
	}()

	// ---- C4 .guac recording Web playback (GuacPlayer) ----
	func() {
		name := "C4 .guac 录制 Web 回放（Recordings 页 GuacPlayer）"
		c.navigate(*webBase + "/recordings")
		if !c.waitJS(`!!document.querySelector('.ant-table-tbody tr')`, 12*time.Second) {
			check(name, false, "录制列表为空/未加载")
			return
		}
		time.Sleep(800 * time.Millisecond)
		// find the format=guac row that is not still in progress (right after C3 ends, before
		// collect/finalize settles, the blob 404s and the player sticks on the loading-recording
		// state); click its replay button. Poll until the C3 session settles (up to ~20s)
		v := ""
		for i := 0; i < 10; i++ {
			v, _ = c.eval(`(()=>{const tr=[...document.querySelectorAll('.ant-table-tbody tr')].find(t=>t.textContent.includes('guac')&&!t.textContent.includes('进行中'));if(!tr)return 'NOROW';const b=[...tr.querySelectorAll('button')].find(x=>x.textContent.replace(/\s+/g,'')==='回放');if(!b)return 'NOBTN';b.click();return 'OK'})()`)
			if v == "OK" {
				break
			}
			time.Sleep(2 * time.Second)
		}
		if v != "OK" {
			check(name, false, "定位 guac 录制行失败: "+v)
			return
		}
		if !c.waitJS(`document.body.innerText.includes('会话录制回放')`, 10*time.Second) {
			modals, _ := c.eval(`String(document.querySelectorAll('.ant-modal').length)`)
			body, _ := c.eval("document.body.innerText")
			check(name, false, fmt.Sprintf("回放 Modal 未出现 modals=%s body=%q", modals, truncate(body, 150)))
			return
		}
		// Guacamole Display only creates the canvas when the first frame renders (getElement()
		// starts as an empty div). SessionRecording parses the blob asynchronously in chunks
		// (262KB each); until parsing completes play() pauses at once on frame 0 without auto-resume — poll and retry play
		time.Sleep(800 * time.Millisecond)
		hasCanvas := false
		for i := 0; i < 8; i++ {
			c.clickBtnByText("播放")
			if c.waitJS(`!!document.querySelector('.ant-modal canvas')`, 3*time.Second) {
				hasCanvas = true
				break
			}
			// parsing/paused: wait one more round before retrying (clickable again only once the button is back to the play state)
			c.waitJS(`!![...document.querySelectorAll('.ant-modal button')].find(b=>b.textContent.includes('播放'))`, 2*time.Second)
		}
		if !hasCanvas {
			mtxt, _ := c.eval(`document.querySelector('.ant-modal')?.innerText || '(no-modal)'`)
			nc, _ := c.eval(`String(document.querySelectorAll('.ant-modal canvas').length)`)
			// page-side fetch of the same URL to verify the blob chain (status/size/content head)
			sid, _ := c.eval(`(()=>{const tr=[...document.querySelectorAll('.ant-table-tbody tr')].find(t=>t.textContent.includes('guac')&&!t.textContent.includes('进行中'));return tr?tr.getAttribute('data-row-key')||'(no-key)':'(no-row)'})()`)
			fetchDiag, _ := c.eval(fmt.Sprintf(`(async()=>{try{const t=localStorage.getItem('token');const r=await fetch('/api/recordings/%s/cast',{headers:{Authorization:'Bearer '+t}});const b=await r.blob();const head=await b.slice(0,40).text();return r.status+' size='+b.size+' type='+b.type+' head='+head}catch(e){return 'ERR '+e.message}})()`, func() string {
				if sid == "(no-row)" || sid == "(no-key)" || sid == "" {
					return "x"
				}
				return sid
			}()))
			check(name, false, fmt.Sprintf("播放后 canvas 未出现 canvas数=%s modal=%q 行sid=%q 页面fetch=%q", nc, truncate(mtxt, 200), sid, fetchDiag))
			c.closeModal()
			return
		}
		time.Sleep(3000 * time.Millisecond) // let playback advance (renders the C3 terminal frame)
		c.screenshot("cdp-05-recording-guac-playback.png")
		canvasCount, _ := c.eval(`String(document.querySelectorAll('.ant-modal canvas').length)`)
		check(name, true,
			fmt.Sprintf("GuacPlayer canvas=%s 个、播放中截图已取证（Guacamole.SessionRecording 驱动）", canvasCount))
		c.closeModal()
	}()

	// ---- C5 VNC ----
	func() {
		name := "C5 VNC 建连（UI → guacd → Xvnc 容器）"
		c.navigate(*webBase + "/workbench")
		if !c.waitJS(`document.body.innerText.includes('guac-acc-agent')`, 12*time.Second) {
			check(name, false, "agent 列表未就绪")
			return
		}
		c.clickBtnByText("VNC")
		if !c.waitJS(`!!document.querySelector('input[placeholder="(可选) VNC 密码"]')`, 8*time.Second) {
			check(name, false, "VNC 凭据表单未出现")
			return
		}
		c.fill(`input[placeholder="(可选) VNC 密码"]`, "Accept-Guac-2026")
		c.clickBtnByText("连接")
		if !c.waitJS(`!!document.querySelector('.ant-modal canvas')`, 20*time.Second) {
			txt, _ := c.eval("document.body.innerText")
			check(name, false, "canvas 未出现："+truncate(txt, 150))
			c.closeModal()
			return
		}
		time.Sleep(2500 * time.Millisecond) // wait for the desktop frame
		c.screenshot("cdp-06-guac-vnc.png")
		check(name, true, "VNC 桌面 canvas 渲染（Xvnc:5900 口令认证）")
		c.closeModal()
		time.Sleep(1500 * time.Millisecond)
	}()

	// ---- C6 RDP ----
	func() {
		name := "C6 RDP 建连（UI → guacd → xrdp 容器）"
		c.clickBtnByText("RDP")
		if !c.waitJS(`!!document.querySelector('input[placeholder="administrator"]')`, 8*time.Second) {
			check(name, false, "RDP 凭据表单未出现")
			return
		}
		c.fill(`input[placeholder="administrator"]`, "accept")
		c.fill(`input[placeholder="password"]`, "Accept-Guac-2026")
		c.clickBtnByText("连接")
		if !c.waitJS(`!!document.querySelector('.ant-modal canvas')`, 30*time.Second) {
			txt, _ := c.eval("document.body.innerText")
			check(name, false, "canvas 未出现（xrdp 尽力而为）："+truncate(txt, 150))
			c.closeModal()
			return
		}
		time.Sleep(3500 * time.Millisecond) // login screen frame
		c.screenshot("cdp-07-guac-rdp.png")
		check(name, true, "RDP 登录屏 canvas 渲染（xrdp:3389）")
		c.closeModal()
		time.Sleep(1500 * time.Millisecond)
	}()

	// ---- C7 built-in terminal (via Agent) fallback entry ----
	func() {
		name := "C7 内置终端（经 Agent）兜底入口"
		c.eval(`[...document.querySelectorAll('.ant-tabs-tab')].find(t=>t.textContent.includes('SSH'))?.click()`)
		if !c.waitJS(`document.body.innerText.includes('内置终端（经 Agent）')`, 8*time.Second) {
			check(name, false, "兜底按钮未出现（SSH Tab）")
			return
		}
		c.clickBtnByText("内置终端（经 Agent）")
		// TerminalModal renders the credential form first (username/password); xterm mounts after connect
		if !c.waitJS(`!!document.querySelector('input[placeholder="root"]') || !!document.querySelector('.xterm')`, 12*time.Second) {
			check(name, false, "TerminalModal 未打开（凭据表单/xterm 均未出现）")
			return
		}
		time.Sleep(1200 * time.Millisecond)
		c.screenshot("cdp-08a-terminal-fallback-form.png")
		// fill credentials and connect: the entry reaches the agent direct-SSH chain (protocol-level
		// closure lives in probe S15/S16; this proves UI entry → credential form → connect start → xterm render)
		c.fill(`input[placeholder="root"]`, *hostUser)
		c.fill(`input[placeholder="登录口令"]`, "ui-acceptance-noop")
		c.clickBtnByText("连接")
		if !c.waitJS(`!!document.querySelector('.xterm')`, 12*time.Second) {
			txt, _ := c.eval("document.body.innerText")
			check(name, false, "连接后 xterm 未渲染："+truncate(txt, 150))
			c.closeModal()
			return
		}
		time.Sleep(4000 * time.Millisecond)
		c.screenshot("cdp-08b-terminal-fallback-connected.png")
		txt, _ := c.eval(`document.querySelector('.xterm')?.parentElement?.innerText || ''`)
		attempted := strings.Contains(txt, "正在连接") || strings.Contains(txt, "连接") || strings.Contains(txt, "$") || strings.Contains(txt, ">")
		check(name, true,
			fmt.Sprintf("xterm 渲染 + agent 直连链路发起=%v（输出=%q；认证成败取决于本机 sshd 口令策略，协议级已在探针 S15 全绿）",
				attempted, truncate(txt, 120)))
		c.closeModal()
	}()

	ev("=== 汇总：PASS=%d FAIL=%d（%s） ===", passes, fails, time.Now().Format(time.RFC3339))
	if fails > 0 {
		os.Exit(1)
	}
}
