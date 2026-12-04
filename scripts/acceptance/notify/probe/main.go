// Notification-channel real-machine acceptance probe (acceptance-checklist "notification channels" row: at least one
// channel must be configured, verified for delivery with the "test notification" button). It walks the real chain as the panel user (REST +
// receiver actually received JSONL + audit surface):
//
//	N0  status surface: GET /api/notification/status → enabled=true, both channels listed
//	    (webhook@127.0.0.1:9700 live sample / @127.0.0.1:9799 dead-port sample)
//	N1  test notification: POST /api/notification/test (TestAll bypasses the event whitelist)
//	    → 200; per-channel results, exactly 2 entries: 9700 ok=true; 9799 ok=false with non-empty error
//	    (delivery failures presented per channel, no 500 masking); the response does not contain the channel secret
//	    (credentials never leave the result surface)
//	N2  receiver actually received: exactly 1 JSONL row, secret_ok=true, body contains
//	    event_type=test / title "Cockpit test notification" (the runtime literal) / level=info
//	    (delivered content matches the payload contract; the dead-port channel must not produce a packet)
//	N3  audit: test lands as resource=notification / action=test /
//	    resource_id=channels exactly once, details contains "sent":1 and "failed":1
//	N4  method surface: GET test=405, status without token=401, unknown subpath=404
//
// ntfy/telegram/herald cloud channels are outside this machine's verification surface (the checklist row notes the blocking item).
// Evidence lands in .acceptance/notify/evidence/ (probe.log + status.json +
// test.json + audit.json); FAIL → exit 1.
package main

import (
	"bytes"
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
)

var (
	apiBase   = flag.String("api", "http://127.0.0.1:19997", "cockpit server 基址")
	adminUser = flag.String("user", "admin", "管理员用户名")
	adminPass = flag.String("pass", "e2e-strong-pass-1", "管理员口令")
	evDir     = flag.String("ev", "", "证据目录（默认 .acceptance/notify/evidence）")
	hookLog   = flag.String("hooks", ".acceptance/notify/evidence/webhooks.jsonl", "接收器收包 JSONL")
	liveTgt   = flag.String("live-target", "127.0.0.1:9700", "活渠道 target（接收器）")
	deadTgt   = flag.String("dead-target", "127.0.0.1:9799", "死渠道 target（失败样本）")
	secret    = flag.String("secret", "notify-accept-secret", "活渠道 X-Cockpit-Secret（泄露断言用）")
)

var (
	evFile = (*os.File)(nil)
	evMu   sync.Mutex
	passes int
	fails  int
	token  string
	httpC  = &http.Client{Timeout: 30 * time.Second}
)

// osExit injection point: the fatal exit is stubbed via stubExit in unit tests; the default value is the original behavior
var osExit = os.Exit

// ---------- evidence ----------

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

func fatal(format string, args ...interface{}) {
	ev("[FATAL] "+format, args...)
	osExit(2)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// saveEV writes a scenario's raw response into the evidence directory
func saveEV(name string, raw []byte) {
	if *evDir == "" {
		return
	}
	_ = os.WriteFile(filepath.Join(*evDir, name), raw, 0o644)
}

// ---------- cockpit REST ----------

func reqJSON(method, url string, body interface{}) (int, []byte) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, rd)
	req.Header.Set("Content-Type", "application/json")
	evMu.Lock()
	tk := token
	evMu.Unlock()
	if tk != "" {
		req.Header.Set("Authorization", "Bearer "+tk)
	}
	resp, err := httpC.Do(req)
	if err != nil {
		return -1, []byte(err.Error())
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// loginAs logs in and returns the token
func loginAs(user, pass string) (string, error) {
	code, raw := reqJSON(http.MethodPost, *apiBase+"/api/auth/login",
		map[string]string{"username": user, "password": pass})
	if code != 200 {
		return "", fmt.Errorf("HTTP %d: %s", code, truncate(string(raw), 200))
	}
	var r struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(raw, &r) != nil || r.Token == "" {
		return "", fmt.Errorf("响应无 token: %s", truncate(string(raw), 200))
	}
	return r.Token, nil
}

// ---------- status / test-result parsing ----------

// statusView is the GET /api/notification/status response (channel summary carries no credentials)
type statusView struct {
	Enabled  bool           `json:"enabled"`
	Channels []channelEntry `json:"channels"`
}

type channelEntry struct {
	Channel string `json:"channel"`
	Target  string `json:"target"`
}

func parseStatus(raw []byte) (*statusView, error) {
	var v statusView
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("bad status: %s", truncate(string(raw), 200))
	}
	return &v, nil
}

// channelOn reports whether channel@target exists in the list (substring match on target)
func channelOn(v *statusView, channel, targetSub string) bool {
	for _, c := range v.Channels {
		if c.Channel == channel && strings.Contains(c.Target, targetSub) {
			return true
		}
	}
	return false
}

// sendResult is one per-channel result of POST /api/notification/test
type sendResult struct {
	Channel string `json:"channel"`
	Target  string `json:"target"`
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
}

func parseTestResults(raw []byte) ([]sendResult, error) {
	var r struct {
		Results []sendResult `json:"results"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("bad test results: %s", truncate(string(raw), 200))
	}
	return r.Results, nil
}

// resultForTarget picks a single channel's result by target substring
func resultForTarget(results []sendResult, targetSub string) *sendResult {
	for i := range results {
		if strings.Contains(results[i].Target, targetSub) {
			return &results[i]
		}
	}
	return nil
}

// ---------- receiver packet parsing ----------

// hookEntry is one webhook_receiver.py JSONL row (timestamp/auth result/body)
type hookEntry struct {
	TS       string `json:"ts"`
	Path     string `json:"path"`
	SecretOK bool   `json:"secret_ok"`
	Body     string `json:"body"`
}

// readJSONL parses received-packet records line by line (empty file = zero packets, not an error)
func readJSONL(path string) ([]hookEntry, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []hookEntry
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e hookEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, fmt.Errorf("bad jsonl line %q: %v", truncate(line, 80), err)
		}
		out = append(out, e)
	}
	return out, nil
}

// ---------- audit parsing ----------

type auditEntry struct {
	Username   string `json:"username"`
	Action     string `json:"action"`
	Resource   string `json:"resource"`
	ResourceID string `json:"resource_id"`
	Details    string `json:"details"`
}

// parseAuditEntries parses the audit list response {data:[...], pagination:...} → entry slice
func parseAuditEntries(raw []byte) ([]auditEntry, error) {
	var r struct {
		Data []auditEntry `json:"data"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("bad audit list: %v", err)
	}
	return r.Data, nil
}

// countAudit returns audit entries matching action+resource_id
func countAudit(entries []auditEntry, action, resourceID string) []auditEntry {
	var out []auditEntry
	for _, e := range entries {
		if e.Action == action && e.ResourceID == resourceID {
			out = append(out, e)
		}
	}
	return out
}

// ---------- scenario orchestration ----------

func main() {
	flag.Parse()
	if *evDir == "" {
		*evDir = ".acceptance/notify/evidence"
	}
	if err := os.MkdirAll(*evDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "evidence dir:", err)
		osExit(2)
	}
	f, err := os.OpenFile(filepath.Join(*evDir, "probe.log"),
		os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "probe.log:", err)
		osExit(2)
	}
	evFile = f
	defer f.Close()

	start := time.Now()
	ev("== 通知渠道真机验收 %s ==", start.Format(time.RFC3339))

	tk, err := loginAs(*adminUser, *adminPass)
	if err != nil {
		fatal("登录失败: %v", err)
	}
	evMu.Lock()
	token = tk
	evMu.Unlock()

	// ---------- N0 status surface ----------
	code, raw := reqJSON(http.MethodGet, *apiBase+"/api/notification/status", nil)
	if code != 200 {
		fatal("N0 status: HTTP %d %s", code, truncate(string(raw), 200))
	}
	saveEV("status.json", raw)
	st, err := parseStatus(raw)
	if err != nil {
		fatal("N0 status 解析: %v", err)
	}
	check("N0 通知服务 enabled", st.Enabled, fmt.Sprintf("enabled=%v channels=%d", st.Enabled, len(st.Channels)))
	check("N0 活渠道在列（webhook@9700）", channelOn(st, "webhook", *liveTgt),
		fmt.Sprintf("channels=%v", st.Channels))
	check("N0 死渠道在列（webhook@9799）", channelOn(st, "webhook", *deadTgt), "")

	// ---------- N1 test notification (same chain as the "test notification" button) ----------
	code, raw = reqJSON(http.MethodPost, *apiBase+"/api/notification/test", nil)
	if code != 200 {
		fatal("N1 test: HTTP %d %s", code, truncate(string(raw), 200))
	}
	saveEV("test.json", raw)
	results, err := parseTestResults(raw)
	if err != nil {
		fatal("N1 test 解析: %v", err)
	}
	live := resultForTarget(results, *liveTgt)
	dead := resultForTarget(results, *deadTgt)
	check("N1 逐渠道结果恰 2 条", len(results) == 2,
		fmt.Sprintf("results=%v", results))
	check("N1 活渠道送达 ok", live != nil && live.OK,
		fmt.Sprintf("live=%+v", live))
	check("N1 死渠道失败呈现（ok=false 且 error 非空，不 500 不掩盖）",
		dead != nil && !dead.OK && dead.Error != "",
		fmt.Sprintf("dead=%+v", dead))
	check("N1 响应不含渠道 secret", !strings.Contains(string(raw), *secret),
		"凭据不出结果面")

	// ---------- N2 receiver actually received ----------
	hooks, err := readJSONL(*hookLog)
	if err != nil {
		fatal("N2 收包读取: %v", err)
	}
	check("N2 收包恰 1 条（死端口渠道不产生收包）", len(hooks) == 1,
		fmt.Sprintf("entries=%d", len(hooks)))
	if len(hooks) == 1 {
		h := hooks[0]
		check("N2 secret 鉴权通过（X-Cockpit-Secret）", h.SecretOK && h.Path == "/hook",
			fmt.Sprintf("path=%s secret_ok=%v", h.Path, h.SecretOK))
		check("N2 载荷契约（event_type=test / title / level=info）",
			strings.Contains(h.Body, `"event_type":"test"`) &&
				strings.Contains(h.Body, "Cockpit 测试通知") &&
				strings.Contains(h.Body, `"level":"info"`),
			truncate(h.Body, 160))
	}

	// ---------- N3 audit ----------
	code, raw = reqJSON(http.MethodGet, *apiBase+"/api/admin/audit/logs?resource=notification&page_size=20", nil)
	if code != 200 {
		fatal("N3 审计查询: HTTP %d", code)
	}
	saveEV("audit.json", raw)
	entries, err := parseAuditEntries(raw)
	if err != nil {
		fatal("N3 审计解析: %v", err)
	}
	tests := countAudit(entries, "test", "channels")
	check("N3 test 审计恰一条（notification/channels）",
		len(tests) == 1 && tests[0].Username == *adminUser,
		fmt.Sprintf("命中 %d 条", len(tests)))
	check("N3 details 计数（sent=1 failed=1）",
		len(tests) == 1 && strings.Contains(tests[0].Details, `"sent":1`) &&
			strings.Contains(tests[0].Details, `"failed":1`),
		truncate(tests[0].Details, 160))

	// ---------- N4 method surface ----------
	code, _ = reqJSON(http.MethodGet, *apiBase+"/api/notification/test", nil)
	check("N4 GET test=405", code == 405, fmt.Sprintf("HTTP %d", code))
	code, _ = reqJSON(http.MethodGet, *apiBase+"/api/notification/nope", nil)
	check("N4 未知子路径=404", code == 404, fmt.Sprintf("HTTP %d", code))
	code, _ = func() (int, []byte) {
		evMu.Lock()
		saved := token
		token = ""
		evMu.Unlock()
		defer func() {
			evMu.Lock()
			token = saved
			evMu.Unlock()
		}()
		return reqJSON(http.MethodGet, *apiBase+"/api/notification/status", nil)
	}()
	check("N4 无 token status=401", code == 401, fmt.Sprintf("HTTP %d", code))

	ev("== 汇总：PASS %d / FAIL %d / 用时 %.1fs ==", passes, fails, time.Since(start).Seconds())
	if f := evFile; f != nil {
		_ = f.Sync()
	}
	if fails > 0 {
		osExit(1)
	}
}
