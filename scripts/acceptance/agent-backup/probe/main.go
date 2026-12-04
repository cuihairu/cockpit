// Agent file backup real-machine probe (acceptance-checklist "backup and
// restore (agent side)" K0-K11, per backup-design.md D1-D29). Depends on the
// local instance started by run-server.sh (server :19998 + agent abk-acc-a1 +
// webhook receiver :9701); every scenario walks the real REST path /
// scheduler loop / agent pack-and-restore / chunked download; fixtures land
// in .acceptance/agent-backup/work/, evidence lands in evidence/.
//
//	K0 Baseline (login/agent online/fixture tree)
//	K1 Create a valid config (manual/retention=2)
//	K2 Validation surface (naming/source/dest/schedule/retention/ghost agent/rclone gate/restore double confirm)
//	K3 Manual run -> tar.gz complete (download vs on-disk sha256 + per-entry diff against the source tree)
//	K4 Symlinks not followed (symlink entries in the archive + Linkname preserved)
//	K5 retention auto-prune (retention=2 run three times -> two artifacts, oldest pruned)
//	K6 Chunked download (256MB sample Content-Length/sha256 vs server VmHWM stable)
//	K7 Restore two-phase (independent empty dir, source tree untouched, non-empty dir rejected, task log readable)
//	K8 Zip Slip crafted sample rejected (out-of-bound entries skipped, never written)
//	K9 backup.failed notification delivered (webhook receiver receives it + run history failed passthrough)
//	K10 Scheduled run fires once on time (daily@HH:mm, probe never calls /run)
//	K11 Downtime catch-up runs exactly once (downtime crosses the due time -> exactly one after recovery, no replay in the next window)
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var (
	apiBase   = flag.String("api", "http://127.0.0.1:19998", "cockpit API base URL")
	apiUser   = flag.String("user", "admin", "登录用户名")
	apiPass   = flag.String("pass", "e2e-strong-pass-1", "登录密码")
	agentID   = flag.String("agent", "abk-acc-a1", "备份目标 agent ID")
	evDir     = flag.String("ev", ".acceptance/agent-backup/evidence", "证据目录")
	workDir   = flag.String("work", ".acceptance/agent-backup/work", "夹具与产物工作目录")
	hookLog   = flag.String("hook-log", ".acceptance/agent-backup/evidence/webhooks.jsonl", "webhook 接收器收包 JSONL")
	pidFile   = flag.String("server-pid", ".acceptance/agent-backup/instance/server.pid", "server pid 文件（读 VmHWM）")
	restartCm = flag.String("restart-cmd", "scripts/acceptance/agent-backup/restart-server.sh 110", "停机重启命令（sh -c 执行，含停机时长）")
	pollStep  = flag.Duration("poll-step", 2*time.Second, "轮询步长")
	maxWait   = flag.Duration("max-wait", 5*time.Minute, "单条件等待上限")
)

// bigFileSize chunked-download sample (random content is incompressible, archive ~=256MB -> thousands of chunks)
const bigFileSize = 256 << 20

// hwmLimitKB server VmHWM cap (buffering the whole 256MB file would surely exceed it; the normal streaming baseline is far lower)
const hwmLimitKB = 300 * 1024

const (
	evFileEvidence = "summary.json"
)

// ---------- scenario orchestration ----------

func main() {
	flag.Parse()
	// work dir feeds the config sources/dest_dir, so it must be absolute (validated on both server and agent)
	if !filepath.IsAbs(*workDir) {
		if abs, aerr := filepath.Abs(*workDir); aerr == nil {
			*workDir = abs
		}
	}
	if err := os.MkdirAll(*evDir, 0o700); err != nil {
		fmt.Println("mkdir evidence:", err)
		osExit(1)
	}
	f, err := os.Create(filepath.Join(*evDir, "probe.log"))
	if err != nil {
		fmt.Println("create evidence:", err)
		osExit(1)
	}
	evMu.Lock()
	evF = f
	evMu.Unlock()
	defer f.Close()
	ev("== Agent 文件备份真机验收 %s ==", time.Now().Format(time.RFC3339))

	// ---------- K0 baseline ----------
	deadline := time.Now().Add(*maxWait)
	for {
		code, _ := req(http.MethodGet, "/health", nil, "")
		if code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			fatal(2, "K0 health 不可达")
		}
		time.Sleep(*pollStep)
	}
	tk, err := loginAs(*apiUser, *apiPass)
	if err != nil {
		fatal(2, "K0 登录失败: %v", err)
	}
	evMu.Lock()
	token = tk
	evMu.Unlock()

	online := false
	deadline = time.Now().Add(90 * time.Second)
	for !online && time.Now().Before(deadline) {
		code, raw := req(http.MethodGet, "/api/agents", nil, token)
		if code == http.StatusOK && bytes.Contains(raw, []byte(`"`+*agentID+`"`)) &&
			bytes.Contains(raw, []byte(`"online"`)) {
			online = true
			break
		}
		time.Sleep(*pollStep)
	}
	check("K0 agent 在线", online, *agentID)
	if !online {
		fatal(2, "K0 agent 未在线，后续场景无意义")
	}
	code, raw := req(http.MethodGet, "/api/backups/configs", nil, token)
	check("K0 配置列表基线为空", code == http.StatusOK && len(mustList(raw)) == 0,
		fmt.Sprintf("HTTP %d", code))

	// Fixture tree: regular files + nesting + two symlinks (relative + absolute)
	if err := os.RemoveAll(*workDir); err != nil {
		fatal(2, "清 work 目录: %v", err)
	}
	src := filepath.Join(*workDir, "src")
	nested := filepath.Join(src, "nested", "sub")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		fatal(2, "建夹具目录: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src, "readme.txt"), []byte("cockpit-agent-backup fixture\n"), 0o644); err != nil {
		fatal(2, "写 readme: %v", err)
	}
	data := make([]byte, 4096)
	if _, err := rand.Read(data); err != nil {
		fatal(2, "写 data.bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src, "data.bin"), data, 0o644); err != nil {
		fatal(2, "写 data.bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nested, "deep.txt"), []byte("deep\n"), 0o644); err != nil {
		fatal(2, "写 deep.txt: %v", err)
	}
	if err := os.Symlink("readme.txt", filepath.Join(src, "link-to-readme")); err != nil {
		fatal(2, "建相对链接: %v", err)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(src, "link-to-abs")); err != nil {
		fatal(2, "建绝对链接: %v", err)
	}
	srcSnap, err := buildTree(src, "src")
	if err != nil {
		fatal(2, "源树快照: %v", err)
	}
	check("K0 夹具树就绪", len(srcSnap) == 8, fmt.Sprintf("entries=%d", len(srcSnap)))

	destDir := filepath.Join(*workDir, "dest")

	// ---------- K1 create a valid config ----------
	cfgOK, err := newConfig("okset", []string{src}, destDir, "manual", 2)
	if err != nil {
		fatal(2, "K1 创建配置: %v", err)
	}
	check("K1 创建配置（manual/retention=2）", cfgOK.ID > 0 && cfgOK.NextRunAt == 0 && cfgOK.Enabled,
		fmt.Sprintf("id=%d next_run_at=%d retention=%d", cfgOK.ID, cfgOK.NextRunAt, cfgOK.Retention))

	// ---------- K2 validation surface ----------
	type badReq struct {
		label string
		body  map[string]interface{}
	}
	matrix := []badReq{
		{"大写名拒绝", map[string]interface{}{"name": "BadName", "sources": []string{src}, "dest_dir": destDir, "schedule": "manual"}},
		{"空 sources 拒绝", map[string]interface{}{"name": "t2", "sources": []string{}, "dest_dir": destDir, "schedule": "manual"}},
		{"相对 source 拒绝", map[string]interface{}{"name": "t3", "sources": []string{"rel/path"}, "dest_dir": destDir, "schedule": "manual"}},
		{"相对 dest 拒绝", map[string]interface{}{"name": "t4", "sources": []string{src}, "dest_dir": "dest", "schedule": "manual"}},
		{"未知调度拒绝", map[string]interface{}{"name": "t5", "sources": []string{src}, "dest_dir": destDir, "schedule": "weekly@1"}},
		{"every:0h 拒绝", map[string]interface{}{"name": "t6", "sources": []string{src}, "dest_dir": destDir, "schedule": "every:0h"}},
		{"every:169h 拒绝", map[string]interface{}{"name": "t7", "sources": []string{src}, "dest_dir": destDir, "schedule": "every:169h"}},
		{"retention 负值拒绝", map[string]interface{}{"name": "t8", "sources": []string{src}, "dest_dir": destDir, "schedule": "manual", "retention": -1}},
		{"retention 366 拒绝", map[string]interface{}{"name": "t9", "sources": []string{src}, "dest_dir": destDir, "schedule": "manual", "retention": 366}},
		{"ghost agent 拒绝", map[string]interface{}{"agent_id": "abk-ghost", "name": "t10", "sources": []string{src}, "dest_dir": destDir, "schedule": "manual"}},
		{"remote_dest 语法拒绝", map[string]interface{}{"name": "t11", "sources": []string{src}, "dest_dir": destDir, "schedule": "manual", "remote_dest": "bad dest"}},
		{"remote_dest 缺 rclone 配置期拦截", map[string]interface{}{"name": "t12", "sources": []string{src}, "dest_dir": destDir, "schedule": "manual", "remote_dest": "fake-remote:cockpit/back"}},
	}
	k2ok := 0
	for _, c := range matrix {
		body := c.body
		if _, hasAgent := body["agent_id"]; !hasAgent {
			body["agent_id"] = *agentID
		}
		if body["name"] == nil {
			body["name"] = "x"
		}
		code, _ := req(http.MethodPost, "/api/backups/configs", body, token)
		if code == http.StatusBadRequest {
			k2ok++
		} else {
			ev("  K2 %s → HTTP %d（期望 400）", c.label, code)
		}
	}
	check("K2 配置校验矩阵 12/12", k2ok == len(matrix), fmt.Sprintf("%d/%d", k2ok, len(matrix)))

	// Parameter validation for restore/delete/download (before any agent call)
	code, _ = req(http.MethodPost, fmt.Sprintf("/api/backups/configs/%d/restore", cfgOK.ID),
		map[string]string{"file": "x.tar.gz", "dest_dir": filepath.Join(*workDir, "r1"), "confirm_name": "y.tar.gz"}, token)
	check("K2 恢复 confirm 不匹配 400", code == http.StatusBadRequest, fmt.Sprintf("HTTP %d", code))
	code, _ = req(http.MethodPost, fmt.Sprintf("/api/backups/configs/%d/restore", cfgOK.ID),
		map[string]string{"file": "x.tar.gz", "dest_dir": "relative", "confirm_name": "x.tar.gz"}, token)
	check("K2 恢复相对 dest 400", code == http.StatusBadRequest, fmt.Sprintf("HTTP %d", code))
	code, _ = req(http.MethodPost, fmt.Sprintf("/api/backups/configs/%d/restore", cfgOK.ID),
		map[string]string{"file": "x.tar.gz", "dest_dir": "/", "confirm_name": "x.tar.gz"}, token)
	check("K2 恢复 / 拒绝", code == http.StatusBadRequest, fmt.Sprintf("HTTP %d", code))
	code, _ = req(http.MethodPost, fmt.Sprintf("/api/backups/configs/%d/files/delete", cfgOK.ID),
		map[string]string{"name": "a/b.tar.gz"}, token)
	check("K2 删除路径穿越名 400", code == http.StatusBadRequest, fmt.Sprintf("HTTP %d", code))
	code, _ = req(http.MethodGet,
		fmt.Sprintf("/api/backups/configs/%d/files/download?name=%s", cfgOK.ID, url.QueryEscape("../evil.tar.gz")), nil, token)
	check("K2 下载穿越名 400", code == http.StatusBadRequest, fmt.Sprintf("HTTP %d", code))

	// ---------- K3 manual run + tar.gz integrity ----------
	if err := runConfig(cfgOK.ID); err != nil {
		fatal(2, "K3 运行: %v", err)
	}
	run1, err := waitTerminalRun(cfgOK.ID, time.Now().Add(*maxWait))
	check("K3 运行 success", err == nil && run1.Status == "success",
		fmt.Sprintf("status=%s err=%v", run1.Status, err))
	if run1.Status != "success" {
		fatal(2, "K3 运行失败: %s", run1.Error)
	}
	files, err := filesOf(cfgOK.ID)
	fname := ""
	if err == nil && len(files) == 1 {
		fname = files[0].Name
	}
	check("K3 产物一件且与历史一致", err == nil && len(files) == 1 && fname == run1.File,
		fmt.Sprintf("files=%d name=%s run.file=%s", len(files), fname, run1.File))
	diskPath := filepath.Join(destDir, fname)
	diskSHA, err := sha256File(diskPath)
	check("K3 盘上产物可读", err == nil, truncate(diskPath, 80))

	var arcBuf bytes.Buffer
	status, clen, dlSHA, err := downloadBackup(cfgOK.ID, fname, &arcBuf)
	check("K3 下载成功", err == nil && status == http.StatusOK && clen == int64(arcBuf.Len()),
		fmt.Sprintf("HTTP %d len=%d", status, clen))
	check("K3 下载 sha256 与盘上一致", err == nil && dlSHA == diskSHA && diskSHA != "",
		truncate(diskSHA, 20))

	arc, err := extractArchive(arcBuf.Bytes())
	var probs []string
	if err != nil {
		probs = []string{err.Error()}
	} else {
		probs = diffEntries(srcSnap, arc)
	}
	check("K3 归档逐条目与源树一致", err == nil && len(probs) == 0,
		func() string {
			if len(probs) > 0 {
				return truncate(strings.Join(probs, "; "), 200)
			}
			return fmt.Sprintf("%d entries", len(srcSnap))
		}())

	// ---------- K4 symlinks not followed ----------
	if arc == nil {
		check("K4 符号链接条目", false, "归档解析失败")
	} else {
		l1, ok1 := arc["src/link-to-readme"]
		l2, ok2 := arc["src/link-to-abs"]
		check("K4 相对链接记为 symlink", ok1 && l1.Kind == "sym" && l1.Link == "readme.txt",
			fmt.Sprintf("%+v", l1))
		check("K4 绝对链接 Linkname 原样保留", ok2 && l2.Kind == "sym" && l2.Link == "/etc/hostname",
			fmt.Sprintf("%+v", l2))
		rm, ok := arc["src/readme.txt"]
		check("K4 链接目标内容仅存一份", ok && rm.Kind == "reg" && rm.SHA == srcSnap["src/readme.txt"].SHA,
			"readme 唯一 reg 条目且内容一致")
	}

	// ---------- K5 retention auto-prune ----------
	if err := runConfig(cfgOK.ID); err != nil {
		fatal(2, "K5 运行 #2: %v", err)
	}
	run2, err := waitTerminalRun(cfgOK.ID, time.Now().Add(*maxWait))
	check("K5 第二次运行 success", err == nil && run2.Status == "success" && run2.File != run1.File,
		fmt.Sprintf("file=%s", run2.File))
	if err := runConfig(cfgOK.ID); err != nil {
		fatal(2, "K5 运行 #3: %v", err)
	}
	run3, err := waitTerminalRun(cfgOK.ID, time.Now().Add(*maxWait))
	check("K5 第三次运行 success", err == nil && run3.Status == "success",
		fmt.Sprintf("file=%s", run3.File))
	files, err = filesOf(cfgOK.ID)
	inList := func(n string) bool {
		for _, fl := range files {
			if fl.Name == n {
				return true
			}
		}
		return false
	}
	prunedGone := false
	if _, serr := os.Stat(filepath.Join(destDir, run1.File)); serr != nil {
		prunedGone = true
	}
	check("K5 retention=2 只留两件", err == nil && len(files) == 2,
		fmt.Sprintf("files=%d", len(files)))
	check("K5 最旧一件被清、最新保留", err == nil && inList(run3.File) && !inList(run1.File) && prunedGone,
		fmt.Sprintf("run1在盘=%v run3在列表=%v", !prunedGone, inList(run3.File)))

	// ---------- K6 chunked download (256MB sample) ----------
	bigPath := filepath.Join(*workDir, "big.bin")
	bf, err := os.Create(bigPath)
	if err != nil {
		fatal(2, "K6 建大样本: %v", err)
	}
	if _, err := io.CopyN(bf, rand.Reader, bigFileSize); err != nil {
		bf.Close()
		fatal(2, "K6 写大样本: %v", err)
	}
	bf.Close()
	cfgBig, err := newConfig("bigset", []string{bigPath}, filepath.Join(*workDir, "dest-big"), "manual", 0)
	if err != nil {
		fatal(2, "K6 创建配置: %v", err)
	}
	if err := runConfig(cfgBig.ID); err != nil {
		fatal(2, "K6 运行: %v", err)
	}
	runBig, err := waitTerminalRun(cfgBig.ID, time.Now().Add(5*time.Minute))
	check("K6 大包运行 success", err == nil && runBig.Status == "success",
		fmt.Sprintf("status=%s err=%v size=%d", runBig.Status, err, runBig.Size))
	hwmBefore, errB := readHWM(*pidFile)
	status, clen, bigSHA, err := downloadBackup(cfgBig.ID, runBig.File, nil)
	diskBig, _ := sha256File(filepath.Join(filepath.Join(*workDir, "dest-big"), runBig.File))
	hwmAfter, errA := readHWM(*pidFile)
	check("K6 Content-Length=文件真长", err == nil && status == http.StatusOK && clen == runBig.Size,
		fmt.Sprintf("len=%d size=%d", clen, runBig.Size))
	check("K6 下载 sha256 与盘上一致", err == nil && bigSHA == diskBig && diskBig != "",
		truncate(bigSHA, 20))
	check("K6 server VmHWM 未随大包增长", errB == nil && errA == nil && hwmBefore < hwmLimitKB && hwmAfter < hwmLimitKB,
		fmt.Sprintf("before=%dkB after=%dkB limit=%dkB chunks=%d",
			hwmBefore, hwmAfter, hwmLimitKB, (runBig.Size+262143)/262144))

	// ---------- K7 restore two-phase ----------
	// Uses the newest artifact (run1 was already pruned by K5 retention -- the restore source must be on disk)
	restoreDir := filepath.Join(*workDir, "restore-7")
	taskID, err := startRestore(cfgOK.ID, run3.File, restoreDir, run3.File)
	check("K7 恢复任务受理", err == nil, truncate(taskID, 24))
	if err != nil {
		fatal(2, "K7 恢复启动: %v", err)
	}
	t, err := waitTerminalTask(cfgOK.ID, taskID, time.Now().Add(*maxWait))
	check("K7 恢复任务 success 且日志可读", err == nil && t.Status == "success" &&
		strings.Contains(t.Log, "[restore] done"),
		truncate(strings.ReplaceAll(t.Log, "\n", " | "), 200))
	restored, err := buildTree(restoreDir, "")
	if err != nil {
		probs = []string{err.Error()}
	} else {
		probs = diffEntries(srcSnap, restored)
	}
	check("K7 独立目录恢复与源树一致", err == nil && len(probs) == 0,
		func() string {
			if len(probs) > 0 {
				return truncate(strings.Join(probs, "; "), 200)
			}
			return "restored=" + filepath.Base(restoreDir)
		}())
	srcSnap2, err := buildTree(src, "src")
	check("K7 源目录零改动", err == nil && len(diffEntries(srcSnap, srcSnap2)) == 0,
		fmt.Sprintf("entries=%d", len(srcSnap2)))
	nonEmpty := filepath.Join(*workDir, "restore-nonempty")
	_ = os.MkdirAll(nonEmpty, 0o700)
	_ = os.WriteFile(filepath.Join(nonEmpty, "keep.txt"), []byte("x"), 0o600)
	code, raw = req(http.MethodPost, fmt.Sprintf("/api/backups/configs/%d/restore", cfgOK.ID),
		map[string]string{"file": run3.File, "dest_dir": nonEmpty, "confirm_name": run3.File}, token)
	check("K7 非空目录拒绝且原因透传", code == http.StatusBadGateway && strings.Contains(string(raw), "not empty"),
		fmt.Sprintf("HTTP %d body=%s", code, truncate(string(raw), 80)))

	// ---------- K8 Zip Slip ----------
	evilPath := filepath.Join(destDir, "evil.tar.gz")
	if err := writeEvilTar(evilPath); err != nil {
		fatal(2, "K8 构造恶意归档: %v", err)
	}
	restoreEvil := filepath.Join(*workDir, "restore-evil")
	esc1 := escapeTarget(restoreEvil, evilEscapeEntries[0])
	esc2 := escapeTarget(restoreEvil, evilEscapeEntries[1])
	taskID, err = startRestore(cfgOK.ID, "evil.tar.gz", restoreEvil, "evil.tar.gz")
	if err != nil {
		fatal(2, "K8 恢复启动: %v", err)
	}
	t, err = waitTerminalTask(cfgOK.ID, taskID, time.Now().Add(*maxWait))
	_, okOK := os.Stat(filepath.Join(restoreEvil, evilOKEntry))
	okContent, _ := os.ReadFile(filepath.Join(restoreEvil, evilOKEntry))
	_, e1err := os.Stat(esc1)
	_, e2err := os.Stat(esc2)
	check("K8 恶意归档恢复完成（越界跳过不中断）", err == nil && t.Status == "success" &&
		strings.Contains(t.Log, "skip unsafe entry"),
		truncate(strings.ReplaceAll(t.Log, "\n", " | "), 200))
	check("K8 正常条目照常恢复", okOK == nil && string(okContent) == "safe-content",
		fmt.Sprintf("content=%q", truncate(string(okContent), 30)))
	check("K8 越界条目未落盘", os.IsNotExist(e1err) && os.IsNotExist(e2err),
		fmt.Sprintf("t1=%s t2=%s", truncate(esc1, 60), truncate(esc2, 60)))
	_ = os.Remove(evilPath)

	// ---------- K9 backup.failed notification ----------
	cfgBad, err := newConfig("badset", []string{"/nonexistent-agent-backup-src-xyz"},
		filepath.Join(*workDir, "dest-bad"), "manual", 0)
	if err != nil {
		fatal(2, "K9 创建配置: %v", err)
	}
	if err := runConfig(cfgBad.ID); err != nil {
		fatal(2, "K9 运行: %v", err)
	}
	runBad, err := waitTerminalRun(cfgBad.ID, time.Now().Add(*maxWait))
	check("K9 失败运行透传历史", err == nil && runBad.Status == "failed" &&
		strings.Contains(runBad.Error, "no source could be archived"),
		truncate(runBad.Error, 120))
	wantRes := fmt.Sprintf(`"resource_id":"%d"`, cfgBad.ID)
	gotHook := false
	var hookDetail string
	deadline = time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		hooks, herr := readJSONL(*hookLog)
		if herr == nil {
			for _, h := range hooks {
				if strings.Contains(h.Body, `"event_type":"backup.failed"`) &&
					strings.Contains(h.Body, wantRes) &&
					strings.Contains(h.Body, `"level":"error"`) {
					gotHook = true
					hookDetail = h.Body
				}
			}
		}
		if gotHook {
			break
		}
		time.Sleep(*pollStep)
	}
	check("K9 webhook 实收 backup.failed", gotHook, truncate(hookDetail, 200))

	// ---------- K10 scheduled run fires once on time ----------
	tCreate := time.Now()
	due := dueOf(tCreate, 2)
	cfgSched, err := newConfig("sched", []string{src}, destDir, dailyAt(tCreate, 2), 1)
	if err != nil {
		fatal(2, "K10 创建调度配置: %v", err)
	}
	time.Sleep(5 * time.Second)
	runs, _ := runsOf(cfgSched.ID)
	check("K10 到点前不提前触发", len(runs) == 0, fmt.Sprintf("runs=%d due=%s", len(runs), due.Format("15:04:05")))
	runSched, err := waitTerminalRun(cfgSched.ID, due.Add(3*time.Minute))
	check("K10 daily@ 到点自动执行一次", err == nil && runSched.Status == "success" &&
		runSched.StartedAt >= due.Unix(),
		fmt.Sprintf("status=%s startedAt=%d due=%d", runSched.Status, runSched.StartedAt, due.Unix()))
	// The probe never calls /run on this config (guaranteed by the code path); the trigger source is the scheduler loop
	cfgAfter, err := configByID(cfgSched.ID)
	wantNext := due.Add(24 * time.Hour).Unix()
	check("K10 next_run_at 推进到次日同点", err == nil && cfgAfter != nil &&
		absDiff(cfgAfter.NextRunAt, wantNext) <= 600,
		func() string {
			if cfgAfter == nil {
				return "config parse failed"
			}
			return fmt.Sprintf("next=%d want≈%d", cfgAfter.NextRunAt, wantNext)
		}())

	// ---------- K11 downtime catch-up runs exactly once ----------
	tCreate2 := time.Now()
	due2 := dueOf(tCreate2, 2)
	cfgCatch, err := newConfig("catchup", []string{src}, destDir, dailyAt(tCreate2, 2), 1)
	if err != nil {
		fatal(2, "K11 创建补跑配置: %v", err)
	}
	// Restart the server 90s before the due time; the downtime window (110s + startup) crosses due2
	time.Sleep(30 * time.Second)
	// The token survives the restart (JWT secret is fixed); health and online status are re-confirmed by the probe
	cmd := exec.Command("sh", "-c", *restartCm)
	out, err := cmd.CombinedOutput()
	check("K11 server 停机重启完成", err == nil, truncate(strings.TrimSpace(string(out)), 120))
	if err != nil {
		fatal(2, "K11 重启失败: %v", err)
	}
	deadline = time.Now().Add(90 * time.Second)
	for {
		code, _ := req(http.MethodGet, "/health", nil, "")
		if code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			fatal(2, "K11 重启后 health 不可达")
		}
		time.Sleep(*pollStep)
	}
	deadline = time.Now().Add(120 * time.Second)
	for {
		code, raw := req(http.MethodGet, "/api/agents", nil, token)
		if code == http.StatusOK && bytes.Contains(raw, []byte(`"`+*agentID+`"`)) &&
			bytes.Contains(raw, []byte(`"online"`)) {
			break
		}
		if time.Now().After(deadline) {
			fatal(2, "K11 agent 未重新在线")
		}
		time.Sleep(*pollStep)
	}
	ev("K11 恢复在线，due2=%s（停机窗已跨过）", due2.Format("15:04:05"))
	runCatch, err := waitTerminalRun(cfgCatch.ID, time.Now().Add(*maxWait))
	runsAfter, _ := runsOf(cfgCatch.ID)
	check("K11 停机跨过后补跑恰一次", err == nil && runCatch.Status == "success" &&
		runCatch.StartedAt >= due2.Unix() && len(runsAfter) == 1,
		fmt.Sprintf("status=%s runs=%d startedAt=%d due=%d", runCatch.Status, len(runsAfter), runCatch.StartedAt, due2.Unix()))
	cfgCatchAfter, _ := configByID(cfgCatch.ID)
	wantNext2 := due2.Add(24 * time.Hour).Unix()
	check("K11 next_run_at 推进到次日同点", cfgCatchAfter != nil &&
		absDiff(cfgCatchAfter.NextRunAt, wantNext2) <= 600,
		func() string {
			if cfgCatchAfter == nil {
				return "config parse failed"
			}
			return fmt.Sprintf("next=%d want≈%d", cfgCatchAfter.NextRunAt, wantNext2)
		}())
	// Observe one full scan cycle more: the catch-up must not replay
	time.Sleep(75 * time.Second)
	runsAfter, _ = runsOf(cfgCatch.ID)
	check("K11 下一扫描窗不重放", len(runsAfter) == 1, fmt.Sprintf("runs=%d", len(runsAfter)))

	// ---------- summary ----------
	raw, _ = json.Marshal(map[string]int{"passes": passes, "fails": fails})
	saveEV(evFileEvidence, raw)
	ev("== 汇总：PASS %d / FAIL %d ==", passes, fails)
	if fails > 0 {
		osExit(1)
	}
	osExit(0)
}

// ---------- helpers ----------

func mustList(raw []byte) []backupConfig {
	list, _ := parseConfigList(raw)
	return list
}

func absDiff(a, b int64) int64 {
	if a > b {
		return a - b
	}
	return b - a
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
