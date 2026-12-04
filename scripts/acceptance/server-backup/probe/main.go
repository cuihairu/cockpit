// Panel database backup (server side) real-machine acceptance probe
// (server-backup-design.md, acceptance-checklist "Panel Database Backup").
// As the panel user walks the real chain (REST + dir artifacts + sqlite3 reopen):
//
//	a  :19995  retention_days=1 (daily cleanup proven)
//	b  :19996  retention_days=0 (0=forever form)
//
//	B0  Login on both instances; config GET baseline (fresh DB -> default 24h/7d)
//	B1  config PUT: a=1h/1d, b=1h/0d; read-back matches
//	B2  Plant a "leftover" old file (legal name + ModTime 2026-07-01), visible
//	    via the list API (strict name check passes, feeds latestServerBackupAt)
//	B3  Scheduled-trigger wait: poll until each instance shows a non-planted
//	    artifact - probe never calls POST /run, so new items only come from
//	    serverBackupLoop's 1h tick (newest=planted old -> since≈96d >= 1h)
//	B4  retention: a's old file is cleaned (ModTime < cutoff=now-1d); b's old
//	    file stays (0=forever, cleanup returns on first line) - one tick, both forms
//	B5  sqlite3 reopen of the scheduled artifact: integrity_check=ok;
//	    users/audit_logs/settings present; rows >=1; size vs live db (compact copy)
//	B6  Manual POST /run (a) -> artifact on disk; download sha256 matches the
//	    disk file; sqlite3 reopen also intact
//	B7  Manual POST /run (b) -> list has exactly three (old+scheduled+manual),
//	    0=forever holds on the manual path too
//	B8  Validation: interval/retention out of range 400; unknown name 404
//	B9  Audit: POST /run (create), config PUT (update), download (export) each
//	    land a server_backup audit entry
//
// Both retention forms are observable only via cleanupServerBackups after a
// loop tick (manual /run runs runServerBackup only, no retention pass); one
// serial instance needs two ticks (2h+); dual instances prove both in one wait.
//
// Evidence goes to .acceptance/server-backup/evidence/ (probe.log +
// config-*.json + list-*.json + run-*.json + sqlite-*.txt + sha256-*.txt +
// audit.json); FAIL -> exit 1.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	apiA      = flag.String("api-a", "http://127.0.0.1:19995", "实例 a（retention=1）基址")
	apiB      = flag.String("api-b", "http://127.0.0.1:19996", "实例 b（retention=0）基址")
	dirA      = flag.String("dir-a", ".acceptance/server-backup/instance-a/data/server-backups", "实例 a 备份目录")
	dirB      = flag.String("dir-b", ".acceptance/server-backup/instance-b/data/server-backups", "实例 b 备份目录")
	adminUser = flag.String("user", "admin", "管理员用户名")
	adminPass = flag.String("pass", "e2e-strong-pass-1", "管理员口令")
	evDir     = flag.String("ev", "", "证据目录（默认 .acceptance/server-backup/evidence）")
	maxWait   = flag.Duration("max-wait", 80*time.Minute, "定时产物最长等待")
	pollStep  = flag.Duration("poll-step", 30*time.Second, "定时产物轮询步长")
)

var (
	evFile = (*os.File)(nil)
	evMu   sync.Mutex
	passes int
	fails  int
	httpC  = &http.Client{Timeout: 30 * time.Second}
)

// fakeOldName is the planted old file's name: strict-mode shape (passes server
// validation into the list); 2026-07-01 -> latestServerBackupAt parses
// since≈96d so the first tick must fire; ModTime outside the retention cutoff
const fakeOldName = "cockpit-20260701-000000.db"

// Behavior-neutral injection point (precedent: jobs/probe pgrepCmd) - fatal
// exit and real sqlite3 command surface are stubbed in unit tests; defaults kept
var (
	osExit = os.Exit
	// sqlite3Cmd needs a real sqlite3 binary (checklist requires reopen checks)
	sqlite3Cmd = func(db, sql string) *exec.Cmd {
		return exec.Command("sqlite3", db, sql)
	}
)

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

// saveEV saves raw scene responses into the evidence dir
func saveEV(name string, raw []byte) {
	if *evDir == "" {
		return
	}
	_ = os.WriteFile(filepath.Join(*evDir, name), raw, 0o644)
}

// ---------- cockpit REST ----------

// req carries the token explicitly (each instance keeps its own; no package-level token)
func req(method, url string, body interface{}, tok string) (int, []byte) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	httpReq, _ := http.NewRequest(method, url, rd)
	httpReq.Header.Set("Content-Type", "application/json")
	if tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := httpC.Do(httpReq)
	if err != nil {
		return -1, []byte(err.Error())
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// loginAs logs in and returns the token
func loginAs(base, user, pass string) (string, error) {
	code, raw := req(http.MethodPost, base+"/api/auth/login",
		map[string]string{"username": user, "password": pass}, "")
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

// ---------- config response parsing ----------

// parseConfigResp config GET/PUT response -> currently effective interval/retention
func parseConfigResp(raw []byte) (int, int, error) {
	var r struct {
		IntervalHours int    `json:"interval_hours"`
		RetentionDays int    `json:"retention_days"`
		RemoteDest    string `json:"remote_dest"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return 0, 0, fmt.Errorf("bad config resp: %s", truncate(string(raw), 200))
	}
	return r.IntervalHours, r.RetentionDays, nil
}

// ---------- backup list parsing ----------

type backupEntry struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

// parseBackups list response {data:[...]} -> entry slice (name desc = newest first)
func parseBackups(raw []byte) ([]backupEntry, error) {
	var r struct {
		Data []backupEntry `json:"data"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("bad backups list: %s", truncate(string(raw), 200))
	}
	return r.Data, nil
}

// findBackup finds an entry by file name
func findBackup(list []backupEntry, name string) *backupEntry {
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

// listHas whether the given file name exists in the list
func listHas(list []backupEntry, name string) bool {
	return findBackup(list, name) != nil
}

// backupNames file-name list (for evidence lines)
func backupNames(list []backupEntry) []string {
	names := make([]string, 0, len(list))
	for _, b := range list {
		names = append(names, b.Name)
	}
	return names
}

// firstOtherName the first name other than exclude (scheduled/manual artifact
// detection: the planted old file's name is fixed, new items must differ)
func firstOtherName(list []backupEntry, exclude string) string {
	for _, b := range list {
		if b.Name != exclude {
			return b.Name
		}
	}
	return ""
}

// ---------- old-file planting / integrity comparison ----------

// plantFakeOld plants a "leftover" backup: legal name + old ModTime. Content
// is arbitrary bytes - list/cleanup/scheduling only look at name and ModTime.
func plantFakeOld(dir, name string, mod time.Time) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("acceptance leftover\n"), 0o600); err != nil {
		return err
	}
	return os.Chtimes(path, mod, mod)
}

// fileSHA256 for download comparison (download matches the disk file byte-for-byte)
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ---------- sqlite3 artifact checks ----------

// sqliteQuery sqlite3 CLI query (output TrimSpace'd; errors carry stderr summary)
func sqliteQuery(db, sql string) (string, error) {
	out, err := sqlite3Cmd(db, sql).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("sqlite3 %s: %v: %s",
			filepath.Base(db), err, truncate(string(out), 200))
	}
	return strings.TrimSpace(string(out)), nil
}

// ---------- audit parsing ----------

type auditEntry struct {
	Username   string `json:"username"`
	Action     string `json:"action"`
	Resource   string `json:"resource"`
	ResourceID string `json:"resource_id"`
	Details    string `json:"details"`
}

// parseAuditEntries audit list response {data:[...], pagination:...} -> entries
func parseAuditEntries(raw []byte) ([]auditEntry, error) {
	var r struct {
		Data []auditEntry `json:"data"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("bad audit list: %v", err)
	}
	return r.Data, nil
}

// countAudit entries matching action+resource_id (B9 asserts exactly-one/>=1)
func countAudit(entries []auditEntry, action, resourceID string) []auditEntry {
	var out []auditEntry
	for _, e := range entries {
		if e.Action == action && e.ResourceID == resourceID {
			out = append(out, e)
		}
	}
	return out
}

// ---------- scene orchestration ----------

func main() {
	flag.Parse()
	if *evDir == "" {
		*evDir = ".acceptance/server-backup/evidence"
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
	ev("== 面板数据库备份真机验收 %s ==", start.Format(time.RFC3339))

	tokA := mustLogin(*apiA)
	tokB := mustLogin(*apiB)

	// fetchListEV pulls the current backup list (raw optionally saved as evidence)
	fetchListEV := func(base, tok, evName string) ([]backupEntry, error) {
		code, raw := req(http.MethodGet, base+"/api/server-backups", nil, tok)
		if code != 200 {
			return nil, fmt.Errorf("HTTP %d: %s", code, truncate(string(raw), 200))
		}
		if evName != "" {
			saveEV(evName, raw)
		}
		return parseBackups(raw)
	}

	// ---------- B0 config baseline ----------
	type instRef struct {
		tag, base, tok string
	}
	instances := []instRef{{"a", *apiA, tokA}, {"b", *apiB, tokB}}
	for _, inst := range instances {
		code, raw := req(http.MethodGet, inst.base+"/api/server-backups/config", nil, inst.tok)
		if code != 200 {
			fatal("B0 config GET (%s): HTTP %d %s", inst.tag, code, truncate(string(raw), 200))
		}
		interval, retention, err := parseConfigResp(raw)
		if err != nil {
			fatal("B0 config 解析 (%s): %v", inst.tag, err)
		}
		saveEV("config-baseline-"+inst.tag+".json", raw)
		check(fmt.Sprintf("B0 config 基线（%s）", inst.tag), interval == 24 && retention == 7,
			fmt.Sprintf("interval=%d retention=%d（新鲜 DB 缺省 24h/7d）", interval, retention))
	}

	// ---------- B1 config PUT ----------
	putCfg := func(inst instRef, interval, retention int) (int, int) {
		code, raw := req(http.MethodPut, inst.base+"/api/server-backups/config",
			map[string]int{"interval_hours": interval, "retention_days": retention}, inst.tok)
		if code != 200 {
			fatal("B1 config PUT (%s): HTTP %d %s", inst.tag, code, truncate(string(raw), 200))
		}
		gi, gr, err := parseConfigResp(raw)
		if err != nil {
			fatal("B1 config 回读 (%s): %v", inst.tag, err)
		}
		saveEV("config-put-"+inst.tag+".json", raw)
		return gi, gr
	}
	ivA, rtA := putCfg(instances[0], 1, 1)
	ivB, rtB := putCfg(instances[1], 1, 0)
	check("B1 config 生效（a: 1h/1d）", ivA == 1 && rtA == 1,
		fmt.Sprintf("回读 interval=%d retention=%d", ivA, rtA))
	check("B1 config 生效（b: 1h/0d）", ivB == 1 && rtB == 0,
		fmt.Sprintf("回读 interval=%d retention=%d", ivB, rtB))

	// ---------- B2 plant old file ----------
	oldMod := time.Date(2026, 7, 1, 0, 0, 0, 0, time.Local)
	for _, inst := range instances {
		dir := *dirA
		if inst.tag == "b" {
			dir = *dirB
		}
		if err := plantFakeOld(dir, fakeOldName, oldMod); err != nil {
			fatal("B2 植入 (%s): %v", inst.tag, err)
		}
		list, err := fetchListEV(inst.base, inst.tok, fmt.Sprintf("list-b2-%s.json", inst.tag))
		if err != nil {
			fatal("B2 列表 (%s): %v", inst.tag, err)
		}
		check(fmt.Sprintf("B2 老文件可见（%s）", inst.tag),
			listHas(list, fakeOldName) && len(list) == 1,
			"names="+strings.Join(backupNames(list), ","))
	}

	// ---------- B3 scheduled-trigger wait ----------
	// The probe never calls POST /run - new artifacts here can only come from
	// a serverBackupLoop tick (cadence 1h; newest=planted old -> since≈96d >=
	// 1h, first tick must run). This wait is the checklist VACUUM INTO evidence.
	ev("B3 等待定时产物（每 %s 轮询，上限 %s；tick 预计 T+60min）…", *pollStep, *maxWait)
	deadline := start.Add(*maxWait)
	var gotA, gotB bool
	var listA, listB []backupEntry
	hasNew := func(l []backupEntry) bool { return firstOtherName(l, fakeOldName) != "" }
	for !gotA || !gotB {
		if time.Now().After(deadline) {
			fatal("B3 超时（%s）：a 有定时产物=%v, b=%v", *maxWait, gotA, gotB)
		}
		time.Sleep(*pollStep)
		if !gotA {
			if l, err := fetchListEV(*apiA, tokA, ""); err == nil && hasNew(l) {
				gotA, listA = true, l
			}
		}
		if !gotB {
			if l, err := fetchListEV(*apiB, tokB, ""); err == nil && hasNew(l) {
				gotB, listB = true, l
			}
		}
	}
	sA := firstOtherName(listA, fakeOldName)
	sB := firstOtherName(listB, fakeOldName)
	waitSec := time.Since(start).Seconds()
	ev("B3 定时产物出现（等待 %.0fs）：a=%s b=%s", waitSec, sA, sB)
	check("B3 定时触发产物（a，非手动）", sA != "",
		fmt.Sprintf("等待 %.0fs 后出现 %s", waitSec, sA))
	check("B3 定时触发产物（b，非手动）", sB != "",
		fmt.Sprintf("等待 %.0fs 后出现 %s", waitSec, sB))

	// ---------- B4 retention, both forms ----------
	// tick loop body: runServerBackup -> cleanupServerBackups; the poll may see
	// "new landed, old not deleted" - give a 10s settle window before asserting
	settleA := time.Now().Add(10 * time.Second)
	var listAAfter []backupEntry
	for {
		l, err := fetchListEV(*apiA, tokA, "")
		if err != nil {
			fatal("B4 列表 (a): %v", err)
		}
		listAAfter = l
		if !listHas(l, fakeOldName) || time.Now().After(settleA) {
			break
		}
		time.Sleep(2 * time.Second)
	}
	listAAfter, err = fetchListEV(*apiA, tokA, "list-b4-a.json")
	if err != nil {
		fatal("B4 列表快照 (a): %v", err)
	}
	_, statA := os.Stat(filepath.Join(*dirA, fakeOldName))
	check("B4 retention=1 按天清理（a 老文件被清）",
		!listHas(listAAfter, fakeOldName) && os.IsNotExist(statA),
		fmt.Sprintf("列表=%s; 老文件 stat=%v", strings.Join(backupNames(listAAfter), ","), statA))

	listBAfter, err := fetchListEV(*apiB, tokB, "list-b4-b.json")
	if err != nil {
		fatal("B4 列表 (b): %v", err)
	}
	_, statB := os.Stat(filepath.Join(*dirB, fakeOldName))
	check("B4 retention=0 永久（b 老文件仍在）",
		listHas(listBAfter, fakeOldName) && statB == nil,
		fmt.Sprintf("列表=%s", strings.Join(backupNames(listBAfter), ",")))

	// ---------- B5 sqlite3 checks on the scheduled artifact ----------
	if sA == "" {
		fatal("B5 实例 a 无定时产物可查")
	}
	dbA := filepath.Join(*dirA, sA)
	integ, err := sqliteQuery(dbA, "PRAGMA integrity_check;")
	check("B5 定时产物 integrity_check=ok", err == nil && integ == "ok",
		fmt.Sprintf("%s: %s", sA, truncate(integ, 40)))
	tables, err := sqliteQuery(dbA,
		"SELECT group_concat(name) FROM sqlite_master WHERE type='table' AND name IN ('users','audit_logs','settings');")
	check("B5 定时产物核心表在（users/audit_logs/settings）",
		err == nil && strings.Contains(tables, "users") &&
			strings.Contains(tables, "audit_logs") && strings.Contains(tables, "settings"),
		truncate(tables, 80))
	userN, errUser := sqliteQuery(dbA, "SELECT COUNT(*) FROM users;")
	userCount, convUser := strconv.Atoi(userN)
	check("B5 定时产物 users 行数 ≥1", errUser == nil && convUser == nil && userCount >= 1,
		"count="+userN)
	auditN, errAudit := sqliteQuery(dbA, "SELECT COUNT(*) FROM audit_logs;")
	auditCount, convAudit := strconv.Atoi(auditN)
	check("B5 定时产物 audit_logs 行数 ≥1", errAudit == nil && convAudit == nil && auditCount >= 1,
		"count="+auditN)
	var sizeLine string
	if info, err := os.Stat(dbA); err == nil {
		sizeLine = fmt.Sprintf("备份=%dB", info.Size())
	}
	if live, err := os.Stat(filepath.Join(filepath.Dir(*dirA), "cockpit.db")); err == nil {
		sizeLine = "线上 db=" + fmt.Sprint(live.Size()) + "B, " + sizeLine
	}
	ev("B5 体积对照（紧凑完整副本，不作硬断言）: %s", sizeLine)
	saveEV("sqlite-"+sA+".txt", []byte(fmt.Sprintf(
		"integrity_check: %s\ntables: %s\nusers: %s\naudit_logs: %s\n%s\n",
		integ, tables, userN, auditN, sizeLine)))

	// ---------- B6 manual backup + download comparison (instance a) ----------
	code, raw := req(http.MethodPost, *apiA+"/api/server-backups/run", nil, tokA)
	if code != 200 {
		fatal("B6 run (a): HTTP %d %s", code, truncate(string(raw), 200))
	}
	saveEV("run-a.json", raw)
	var runResp struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(raw, &runResp)
	mA := runResp.Name
	_, statM := os.Stat(filepath.Join(*dirA, mA))
	check("B6 手动产物落盘", statM == nil, mA)

	code, raw = req(http.MethodGet, *apiA+"/api/server-backups/"+mA+"/download", nil, tokA)
	check("B6 下载 HTTP 200", code == 200, fmt.Sprintf("HTTP %d, %d bytes", code, len(raw)))
	sumAPI := ""
	if code == 200 {
		h := sha256.Sum256(raw)
		sumAPI = hex.EncodeToString(h[:])
	}
	sumDisk, errDisk := fileSHA256(filepath.Join(*dirA, mA))
	check("B6 下载与盘上文件 sha256 一致",
		errDisk == nil && sumAPI != "" && sumAPI == sumDisk, sumDisk)
	saveEV("sha256-a.txt", []byte("api="+sumAPI+"\ndisk="+sumDisk+"\n"))

	integM, errIntegM := sqliteQuery(filepath.Join(*dirA, mA), "PRAGMA integrity_check;")
	check("B6 手动产物 integrity_check=ok", errIntegM == nil && integM == "ok",
		fmt.Sprintf("%s: %s", mA, truncate(integM, 40)))

	// ---------- B7 manual backup (instance b, 0=forever coexistence) ----------
	code, raw = req(http.MethodPost, *apiB+"/api/server-backups/run", nil, tokB)
	if code != 200 {
		fatal("B7 run (b): HTTP %d %s", code, truncate(string(raw), 200))
	}
	saveEV("run-b.json", raw)
	_ = json.Unmarshal(raw, &runResp)
	listB3, err := fetchListEV(*apiB, tokB, "list-b7-b.json")
	if err != nil {
		fatal("B7 列表 (b): %v", err)
	}
	check("B7 0=永久 三件共存（老+定时+手动）",
		len(listB3) == 3 && listHas(listB3, fakeOldName) && listHas(listB3, runResp.Name),
		"names="+strings.Join(backupNames(listB3), ","))

	// ---------- B8 validation surface ----------
	code, _ = req(http.MethodPut, *apiA+"/api/server-backups/config",
		map[string]int{"interval_hours": 200}, tokA)
	check("B8 interval 越界 400", code == 400, fmt.Sprintf("HTTP %d", code))
	code, _ = req(http.MethodPut, *apiA+"/api/server-backups/config",
		map[string]int{"retention_days": -1}, tokA)
	check("B8 retention 负值 400", code == 400, fmt.Sprintf("HTTP %d", code))
	code, _ = req(http.MethodGet, *apiA+"/api/server-backups/cockpit-20990101-000000.db/download", nil, tokA)
	check("B8 未知名 download 404", code == 404, fmt.Sprintf("HTTP %d", code))
	code, _ = req(http.MethodDelete, *apiA+"/api/server-backups/cockpit-20990101-000000.db", nil, tokA)
	check("B8 未知名 delete 404", code == 404, fmt.Sprintf("HTTP %d", code))

	// ---------- B9 audit ----------
	code, raw = req(http.MethodGet, *apiA+"/api/admin/audit/logs?resource=server_backup&page_size=50", nil, tokA)
	if code != 200 {
		fatal("B9 审计查询: HTTP %d", code)
	}
	saveEV("audit.json", raw)
	entries, err := parseAuditEntries(raw)
	if err != nil {
		fatal("B9 审计解析: %v", err)
	}
	creates := countAudit(entries, "create", mA)
	check("B9 手动备份 create 审计恰一条",
		len(creates) == 1 && creates[0].Username == *adminUser,
		fmt.Sprintf("resource_id=%s 命中 %d 条", mA, len(creates)))
	exports := countAudit(entries, "export", mA)
	check("B9 download export 审计 ≥1", len(exports) >= 1,
		fmt.Sprintf("命中 %d 条", len(exports)))
	updates := countAudit(entries, "update", "config")
	check("B9 config PUT update 审计 ≥1", len(updates) >= 1,
		fmt.Sprintf("命中 %d 条", len(updates)))

	ev("== 汇总：PASS %d / FAIL %d / 用时 %.0fs ==", passes, fails, time.Since(start).Seconds())
	if f := evFile; f != nil {
		_ = f.Sync()
	}
	if fails > 0 {
		osExit(1)
	}
}

// mustLogin terminates on login failure
func mustLogin(base string) string {
	tk, err := loginAs(base, *adminUser, *adminPass)
	if err != nil {
		fatal("登录失败（%s）: %v", base, err)
	}
	return tk
}
