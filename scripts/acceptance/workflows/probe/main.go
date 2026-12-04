// Workflow orchestration real-machine acceptance probe (workflow-design.md M1, acceptance-checklist
// "Workflow orchestration" section). Walks the real path as a panel user (REST + agent RPC +
// audit/permission face):
//
//	W0  preconditions: login; target agent online; definition ledger readable (baseline count)
//	W1  async Job: create 201 and stays pending forever (W1 contract, deterministic after fix 0d065a1) →
//	    poll success/exit 0/non-empty output; actor/params round trip; start/finish times settle
//	W2  one real-machine orchestration round: uptime → df -h | head -1 two-step chain, run success, step
//	    snapshots success+jobId, attempts=1; run-linked Job ledger actor=workflow
//	W3  fail-stop: true / exit 3 / echo never → run failed; third step stays
//	    pending with no Job (advancement stopped); the run ledger has exactly 2 Jobs
//	W4  retry: marker-file command retry=1 → attempts=2, two Job rows, interval
//	    ≈5s (workflowRetryInterval, asserted in a [4s,10s] band)
//	W5  cancel (after M2c C8): cancelling an in-flight sleep step → 200 cancelled; the in-flight step
//	    is killed by job.cancel and lands cancelled + stopReason (if not killed it runs the full 12s and
//	    land success, so the poll condition never matches → timeout failure, deterministic verdict); later steps
//	    do not advance (stay pending, no Job); a second cancel returns 409
//	W6  re-entry/freeze: while a run is active, same-definition run 409 / PUT 409 / DELETE 409
//	W7  offline ghost target → 503, no run created (same semantics as a single Job, no ghosts);
//	    DELETE 200 once no run is active
//	W8  permissions and audit: viewer (workflows:read) reads 200 writes 403; a custom role
//	    without permissions gets 403 everywhere; audit covers create/run/cancel for resource=workflow
//	W9  Job cancel semantics (after M2c C6): cancelling a running Job returns 200 and the killed job
//	    lands cancelled quickly (waiting for natural completion = success after 12s would time out the poll),
//	    terminal-state re-cancel 409, ghost 404, GET /cancel 405
//	W10 multi-target fan-out (M2b): both hosts run sequentially, run success, per-host snapshots success+independent
//	    jobId, ledger 2 rows per host; first-host failure stops (second host pending, no Job); a ghost mixed in
//	    → 503, no run created (F8 per-host validation extends W7)
//	W11 step variable passing (M2a): a later command {{steps.NAME.output}} is resolved
//	    server-side into the earlier step's output (Job params carry no template text); the agent receives
//	    the resolved command and produces the concatenated output; the definition file keeps the template text (snapshot-is-truth, same boundary as W6)
//
// Evidence lands in .acceptance/workflows/evidence/ (probe.log + raw scenario responses);
// FAIL → exit 1.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	apiBase   = flag.String("api", "http://127.0.0.1:20010", "cockpit server 基址")
	adminUser = flag.String("user", "admin", "管理员用户名")
	adminPass = flag.String("pass", "e2e-strong-pass-1", "管理员口令")
	evDir     = flag.String("ev", "", "证据目录（默认 .acceptance/workflows/evidence）")
	agentA1   = flag.String("a1", "workflows-acc-a1", "在线执行目标 agent")
	agentA2   = flag.String("a2", "workflows-acc-a2", "第二在线执行目标（W10 扇出）")
	ghostID   = flag.String("ghost", "workflows-acc-ghost", "从未注册的 agent id（offline 样本）")
)

// Behavior-neutral injection point (precedent: jobs/probe osExit) — fatal exit gets a unit-test
// injection stub to cover the branch; the default is the original behavior
var osExit = os.Exit

// ---------- scenarios ----------

func main() {
	flag.Parse()
	if _, err := os.Stat("go.mod"); err != nil {
		fatal("请在仓库根目录运行（找不到 go.mod）")
	}
	repo, _ := os.Getwd()
	if *evDir == "" {
		*evDir = filepath.Join(repo, ".acceptance/workflows/evidence")
	}
	_ = os.MkdirAll(*evDir, 0o755)
	f, err := os.Create(filepath.Join(*evDir, "probe.log"))
	if err != nil {
		fatal("证据文件创建失败: %v", err)
	}
	evFile = f
	defer evFile.Close()

	ev("=== Workflow 编排真机验收 %s ===", time.Now().Format(time.RFC3339))
	ev("api=%s a1=%s ghost=%s", *apiBase, *agentA1, *ghostID)

	// ---- W0 preconditions ----
	wfBaseline := 0
	func() {
		name := "W0 前置：登录 + 目标 agent 在线 + 定义台账可读"
		login()
		online, err := agentOnline(*agentA1)
		if err != nil {
			check(name, false, err.Error())
			fatal("目标 agent 不在线——先跑 run-server.sh")
		}
		online2, err := agentOnline(*agentA2)
		if err != nil {
			check(name, false, err.Error())
			fatal("扇出目标 agent 不在线——先跑 run-server.sh（双台）")
		}
		code, raw := reqJSON(http.MethodGet, *apiBase+"/api/workflows", nil)
		if code != 200 {
			check(name, false, fmt.Sprintf("GET /api/workflows code=%d %s", code, truncate(string(raw), 120)))
			fatal("定义台账不可读")
		}
		var l struct {
			Workflows []json.RawMessage `json:"workflows"`
		}
		_ = json.Unmarshal(raw, &l)
		wfBaseline = len(l.Workflows)
		check(name, true, fmt.Sprintf("agent=%s/%s online=%v/%v 定义基线=%d", *agentA1, *agentA2, online, online2, wfBaseline))
	}()

	// ---- W1 async Job contract ----
	func() {
		name := "W1 异步 Job：201 恒 pending → 轮询 success/exit 0/输出非空"
		cmd := "echo W1-OUTPUT-MARK && uptime"
		code, raw := reqJSON(http.MethodPost, *apiBase+"/api/jobs", map[string]interface{}{
			"type": "agent.exec", "target": *agentA1,
			"parameters": map[string]interface{}{"command": cmd, "timeout_s": 60},
		})
		saveEV("create-W1.json", raw)
		if code != http.StatusCreated {
			check(name, false, fmt.Sprintf("HTTP %d（want 201）: %s", code, truncate(string(raw), 200)))
			return
		}
		pending, err := parseJob(raw)
		if err != nil {
			check(name, false, err.Error())
			return
		}
		if pending.Status != "pending" || pending.Actor != *adminUser {
			check(name, false, fmt.Sprintf("创建契约: status=%q actor=%q（want pending/%s）",
				pending.Status, pending.Actor, *adminUser))
			return
		}
		v, err := awaitJob(pending.ID, 30*time.Second)
		if err != nil {
			check(name, false, "轮询终态: "+err.Error())
			return
		}
		saveEV("final-W1.json", mustJSON(v))
		cmdBack, _ := v.Parameters["command"].(string)
		check(name, v.Status == "success" && v.ExitCode == 0 &&
			strings.Contains(v.Output, "W1-OUTPUT-MARK") &&
			v.Actor == *adminUser && cmdBack == cmd &&
			v.StartedAt != nil && v.FinishedAt != nil,
			fmt.Sprintf("pending 契约+终态 success/exit0/输出标记/params 往返/起止落定 id=%s",
				truncate(v.ID, 12)))
	}()

	// ---- W2 one real-machine orchestration round ----
	w2WfID, w2RunID := "", ""
	func() {
		name := "W2 真机编排一轮：两步链 run success/步骤快照/Job 台账 actor=workflow"
		w2WfID = wfCreate("wf-acc-chain", []map[string]interface{}{
			step("s1-uptime", *agentA1, "uptime", nil),
			step("s2-disk", *agentA1, "df -h | head -1", nil),
		})
		run, raw := wfRun(w2WfID)
		w2RunID = run.ID
		saveEV("run-W2.json", raw)
		final, err := pollRun(run.ID, func(rv *runView) bool { return isRunTerminal(rv.Status) }, 60*time.Second)
		if err != nil {
			check(name, false, "轮询 run: "+err.Error())
			return
		}
		saveEV("final-W2.json", mustJSON(final))
		stepsOK := len(final.Steps) == 2 &&
			final.Steps[0].Status == "success" && final.Steps[0].JobID != "" && final.Steps[0].Attempts == 1 &&
			final.Steps[1].Status == "success" && final.Steps[1].JobID != "" && final.Steps[1].Attempts == 1
		headOK := final.Status == "success" && final.Actor == *adminUser && final.FinishedAt != nil
		jobs, jerr := jobsByRun(run.ID)
		jobsOK := jerr == nil && len(jobs) == 2
		for _, j := range jobs {
			if j.Actor != "workflow" || j.Status != "success" {
				jobsOK = false
			}
		}
		saveEV("jobs-W2.json", mustJSON(jobs))
		check(name, stepsOK && headOK && jobsOK,
			fmt.Sprintf("run=%s status=%s 步骤快照=%v 台账=%d 条 actor=workflow=%v",
				truncate(run.ID, 12), final.Status, stepsOK, len(jobs), jobsOK))
	}()

	// ---- W3 fail-stop ----
	func() {
		name := "W3 失败停：exit 3 → run failed/第三步 pending 无 Job"
		wfID := wfCreate("wf-acc-failstop", []map[string]interface{}{
			step("s1-true", *agentA1, "true", nil),
			step("s2-fail", *agentA1, "exit 3", nil),
			step("s3-never", *agentA1, "echo never-reached", nil),
		})
		run, raw := wfRun(wfID)
		saveEV("run-W3.json", raw)
		final, err := pollRun(run.ID, func(rv *runView) bool { return isRunTerminal(rv.Status) }, 60*time.Second)
		if err != nil {
			check(name, false, "轮询 run: "+err.Error())
			return
		}
		saveEV("final-W3.json", mustJSON(final))
		snapshotOK := len(final.Steps) == 3 &&
			final.Steps[0].Status == "success" &&
			final.Steps[1].Status == "failed" && final.Steps[1].Attempts == 1 &&
			final.Steps[2].Status == "pending" && final.Steps[2].JobID == ""
		jobs, jerr := jobsByRun(run.ID)
		jobsOK := jerr == nil && len(jobs) == 2 // the third step never created a Job (advancement stopped)
		check(name, final.Status == "failed" && snapshotOK && jobsOK,
			fmt.Sprintf("status=%s 快照[ok/%s/pending=%v] 台账=%d 条（第三步无 Job）",
				final.Status, final.Steps[1].Status, snapshotOK, len(jobs)))
	}()

	// ---- W4 retry ----
	func() {
		name := "W4 重试 retry=1 → attempts=2/两条 Job 行/间隔≈5s"
		marker := fmt.Sprintf("/tmp/wf-acc-retry-%d", time.Now().UnixNano())
		cmd := fmt.Sprintf("if [ -f %s ]; then echo retry-pass; else touch %s; exit 1; fi", marker, marker)
		wfID := wfCreate("wf-acc-retry", []map[string]interface{}{
			step("s1-retry", *agentA1, cmd, map[string]interface{}{"retry": 1}),
		})
		run, raw := wfRun(wfID)
		saveEV("run-W4.json", raw)
		final, err := pollRun(run.ID, func(rv *runView) bool { return isRunTerminal(rv.Status) }, 90*time.Second)
		if err != nil {
			check(name, false, "轮询 run: "+err.Error())
			return
		}
		saveEV("final-W4.json", mustJSON(final))
		jobs, jerr := jobsByRun(run.ID)
		saveEV("jobs-W4.json", mustJSON(jobs))
		if jerr != nil || len(jobs) != 2 || len(final.Steps) != 1 {
			check(name, false, fmt.Sprintf("台账 %d 条（want 2）/步骤数 %d err=%v", len(jobs), len(final.Steps), jerr))
			return
		}
		// ledger is newest-first: jobs[0]=2nd attempt (success), jobs[1]=1st (failed exit 1)
		attempt2, attempt1 := jobs[0], jobs[1]
		gapOK := false
		if attempt1.CreatedAt != nil && attempt2.CreatedAt != nil {
			t1, e1 := time.Parse(time.RFC3339, *attempt1.CreatedAt)
			t2, e2 := time.Parse(time.RFC3339, *attempt2.CreatedAt)
			if e1 == nil && e2 == nil {
				gap := t2.Sub(t1)
				gapOK = gap >= 4*time.Second && gap <= 10*time.Second
			}
		}
		check(name, final.Status == "success" && final.Steps[0].Attempts == 2 &&
			attempt2.Status == "success" && strings.Contains(attempt2.Output, "retry-pass") &&
			attempt1.Status == "failed" && attempt1.ExitCode == 1 && gapOK,
			fmt.Sprintf("attempts=%d 尝试2=%s(输出标记=%v) 尝试1=%s(exit=%d) 间隔∈[4s,10s]=%v",
				final.Steps[0].Attempts, attempt2.Status,
				strings.Contains(attempt2.Output, "retry-pass"), attempt1.Status, attempt1.ExitCode, gapOK))
	}()

	// ---- W5+W6 cancel and re-entry/freeze ----
	func() {
		name := "W5+W6 取消与重入/冻结：active run 409 面 + 在途取消击杀（M2c C8）"
		steps := []map[string]interface{}{
			step("s1-sleep", *agentA1, "sleep 12", nil),
			step("s2-after", *agentA1, "echo after-cancel", nil),
		}
		wfID := wfCreate("wf-acc-cancel", steps)
		run, raw := wfRun(wfID)
		saveEV("run-W5.json", raw)

		// W6 re-entry/freeze: while the run is in flight, same-definition run/PUT/DELETE all 409
		cRun, _ := reqJSON(http.MethodPost, *apiBase+"/api/workflows/"+wfID+"/run", nil)
		cPut, _ := reqJSON(http.MethodPut, *apiBase+"/api/workflows/"+wfID,
			map[string]interface{}{"name": "wf-acc-cancel", "steps": steps})
		cDel, _ := reqJSON(http.MethodDelete, *apiBase+"/api/workflows/"+wfID, nil)
		freezeOK := cRun == http.StatusConflict && cPut == http.StatusConflict && cDel == http.StatusConflict

		// wait until s1's Job is truly in flight (run step snapshots do not track running; observed via the Job ledger)
		_, perr := pollJobsByRun(run.ID, func(jobs []jobView) bool {
			return len(jobs) == 1 && jobs[0].Status == "running"
		}, 15*time.Second)
		if perr != nil {
			check(name, false, "等在途步骤: "+perr.Error())
			return
		}
		code, craw := reqJSON(http.MethodPost, *apiBase+"/api/workflow-runs/"+run.ID+"/cancel", nil)
		saveEV("cancel-W5.json", craw)
		if code != 200 {
			check(name, false, fmt.Sprintf("cancel HTTP %d: %s", code, truncate(string(craw), 160)))
			return
		}
		cv, _ := parseRun(craw)
		// M2c C8: the in-flight sleep is killed by job.cancel and lands cancelled + stopReason;
		// if not killed it runs the full 12s to success and this poll condition never matches → timeout failure
		final, ferr := pollRun(run.ID, func(rv *runView) bool {
			return len(rv.Steps) == 2 && isJobTerminal(rv.Steps[0].Status)
		}, 30*time.Second)
		if ferr != nil {
			check(name, false, "等在途步骤终态: "+ferr.Error())
			return
		}
		saveEV("final-W5.json", mustJSON(final))
		killed := final.Status == "cancelled" &&
			final.Steps[0].Status == "cancelled" &&
			final.Steps[0].StopReason == "run cancelled" &&
			final.Steps[1].Status == "pending" && final.Steps[1].JobID == "" &&
			final.FinishedAt != nil
		jobs, _ := jobsByRun(run.ID)
		ledgerOK := len(jobs) == 1 && jobs[0].Status == "cancelled" // no orphan pending rows
		cAgain, rawAgain := reqJSON(http.MethodPost, *apiBase+"/api/workflow-runs/"+run.ID+"/cancel", nil)
		cAgainOK := cAgain == http.StatusConflict && strings.Contains(string(rawAgain), "not running")
		check(name, freezeOK && cv != nil && cv.Status == "cancelled" &&
			killed && ledgerOK && cAgainOK,
			fmt.Sprintf("冻结面 run/PUT/DELETE=%d/%d/%d cancel=cancelled+finishedAt 击杀=%v 台账=%d 条 cancelled=%v 再取消 409=%v",
				cRun, cPut, cDel, killed, len(jobs), ledgerOK, cAgainOK))
	}()

	// ---- W7 offline ghost creates no run ----
	func() {
		name := "W7 离线 ghost 目标 → 503 不建 run/无 active run 后 DELETE 200"
		wfID := wfCreate("wf-acc-offline", []map[string]interface{}{
			step("s1-ghost", *ghostID, "echo should-not-run", nil),
		})
		code, raw := reqJSON(http.MethodPost, *apiBase+"/api/workflows/"+wfID+"/run", nil)
		saveEV("run503-W7.json", raw)
		runs503, rerr := wfRunsCount(wfID)
		codeDel, rawDel := reqJSON(http.MethodDelete, *apiBase+"/api/workflows/"+wfID, nil)
		delOK := codeDel == 200 && strings.Contains(string(rawDel), `"deleted":true`)
		check(name, code == http.StatusServiceUnavailable &&
			strings.Contains(string(raw), "agent offline") && rerr == nil && runs503 == 0 && delOK,
			fmt.Sprintf("HTTP=%d 含 agent offline=%v run 台账=%d 条（不落幽灵） DELETE=%d",
				code, strings.Contains(string(raw), "agent offline"), runs503, codeDel))
	}()

	// ---- W8 permissions and audit ----
	func() {
		name := "W8 权限与审计：viewer 读 200 写 403/无权限角色全 403/审计三动作齐"
		if w2RunID == "" || w2WfID == "" {
			check(name, false, "W2 未产出 run 样本——先修 W2")
			return
		}
		adminTok := ""
		evMu.Lock()
		adminTok = token
		evMu.Unlock()

		allOK := true
		var detail []string

		// viewer: workflows:read (included by role seeding) → list/run detail 200; write face 403
		code, raw := reqJSON(http.MethodPost, *apiBase+"/api/users", map[string]interface{}{
			"username": "workflows-acc-viewer", "password": "acc-viewer-pass-1", "role": "viewer"})
		if code != http.StatusCreated {
			allOK = false
			detail = append(detail, fmt.Sprintf("建 viewer 用户=%d %s", code, truncate(string(raw), 100)))
		}
		vTok, err := loginAs("workflows-acc-viewer", "acc-viewer-pass-1")
		if err != nil {
			check(name, false, "viewer 登录: "+err.Error())
			return
		}
		setToken(vTok)
		cList, _ := reqJSON(http.MethodGet, *apiBase+"/api/workflows", nil)
		cRunGet, _ := reqJSON(http.MethodGet, *apiBase+"/api/workflow-runs/"+w2RunID, nil)
		cCreate, wraw := reqJSON(http.MethodPost, *apiBase+"/api/workflows", map[string]interface{}{
			"name": "should-not-create", "steps": []map[string]interface{}{
				step("s1", *agentA1, "true", nil)}})
		cRunPost, _ := reqJSON(http.MethodPost, *apiBase+"/api/workflows/"+w2WfID+"/run", nil)
		cCancel, _ := reqJSON(http.MethodPost, *apiBase+"/api/workflow-runs/"+w2RunID+"/cancel", nil)
		viewerOK := cList == 200 && cRunGet == 200 &&
			cCreate == 403 && cRunPost == 403 && cCancel == 403
		detail = append(detail, fmt.Sprintf("viewer 列表=%d run详情=%d 建=%d 触发=%d 取消=%d",
			cList, cRunGet, cCreate, cRunPost, cCancel))
		if !viewerOK {
			allOK = false
			detail = append(detail, truncate(string(wraw), 120))
		}

		// creating role/user is a roles/users admin face — restore the admin token first (jobs probe J8 precedent)
		setToken(adminTok)
		code, raw = reqJSON(http.MethodPost, *apiBase+"/api/roles", map[string]interface{}{
			"name": "wf-acc-norole", "permissions": []string{"dns:read"}})
		if code != http.StatusCreated {
			allOK = false
			detail = append(detail, fmt.Sprintf("建角色=%d %s", code, truncate(string(raw), 100)))
		}
		code, raw = reqJSON(http.MethodPost, *apiBase+"/api/users", map[string]interface{}{
			"username": "workflows-acc-norole", "password": "acc-norole-pass-1", "role": "wf-acc-norole"})
		if code != http.StatusCreated {
			allOK = false
			detail = append(detail, fmt.Sprintf("建 norole 用户=%d %s", code, truncate(string(raw), 100)))
		}
		nTok, err := loginAs("workflows-acc-norole", "acc-norole-pass-1")
		if err != nil {
			check(name, false, "norole 登录: "+err.Error())
			return
		}
		setToken(nTok)
		nList, _ := reqJSON(http.MethodGet, *apiBase+"/api/workflows", nil)
		nRun, wraw2 := reqJSON(http.MethodPost, *apiBase+"/api/workflows/"+w2WfID+"/run", nil)
		noroleOK := nList == 403 && nRun == 403
		detail = append(detail, fmt.Sprintf("norole 列表=%d 触发=%d", nList, nRun))
		if !noroleOK {
			allOK = false
			detail = append(detail, truncate(string(wraw2), 120))
		}

		// audit: the create/run/cancel trio for resource=workflow (produced by this round's real operations)
		setToken(adminTok)
		code, raw = reqJSON(http.MethodGet,
			*apiBase+"/api/admin/audit/logs?resource=workflow&page_size=100", nil)
		saveEV("audit-workflow.json", raw)
		entries, aerr := parseAuditEntries(raw)
		if aerr != nil || code != 200 {
			allOK = false
			detail = append(detail, fmt.Sprintf("审计读取=%d err=%v", code, aerr))
		} else {
			nCreate := countAuditByAction(entries, "workflow_create")
			nRun := countAuditByAction(entries, "workflow_run")
			nCancel := countAuditByAction(entries, "workflow_cancel")
			auditOK := nCreate >= 3 && nRun >= 2 && nCancel >= 1
			detail = append(detail, fmt.Sprintf("审计 create=%d run=%d cancel=%d", nCreate, nRun, nCancel))
			if !auditOK {
				allOK = false
			}
		}

		setToken(adminTok) // restore (later scenarios/summary send no more requests; defensive restore)
		check(name, allOK, strings.Join(detail, "；"))
	}()

	// ---- W9 Job cancel semantics (M2c C6) ----
	func() {
		name := "W9 Job cancel：running 可撤击杀 200+cancelled/终态再取消 409/ghost 404/GET cancel 405"
		code, raw := reqJSON(http.MethodPost, *apiBase+"/api/jobs", map[string]interface{}{
			"type": "agent.exec", "target": *agentA1,
			"parameters": map[string]interface{}{"command": "sleep 12", "timeout_s": 30},
		})
		if code != http.StatusCreated {
			check(name, false, fmt.Sprintf("建 Job HTTP %d（want 201）: %s", code, truncate(string(raw), 160)))
			return
		}
		pending, err := parseJob(raw)
		if err != nil {
			check(name, false, err.Error())
			return
		}
		// wait for dispatch into running (M2c C6: running goes through the job.cancel RPC for a real kill)
		v, werr := pollJob(pending.ID, func(j *jobView) bool { return j.Status == "running" }, 10*time.Second)
		if werr != nil {
			check(name, false, "等 running: "+werr.Error())
			return
		}
		codeC, _ := reqJSON(http.MethodPost, *apiBase+"/api/jobs/"+v.ID+"/cancel", nil)
		cancelAccepted := codeC == http.StatusOK
		// kill determinism: if sleep 12 is not killed it runs to completion and lands success, so the
		// poll for cancelled never matches → timeout failure (10s << 12s, double guard)
		killed, kerr := pollJob(v.ID, func(j *jobView) bool { return j.Status == "cancelled" }, 10*time.Second)
		// re-cancel in a terminal state returns 409 (C6: terminal states are always rejected as-is)
		cAgain, rawAgain := reqJSON(http.MethodPost, *apiBase+"/api/jobs/"+v.ID+"/cancel", nil)
		againOK := cAgain == http.StatusConflict && strings.Contains(string(rawAgain), "already finished")
		codeGhost, _ := reqJSON(http.MethodPost, *apiBase+"/api/jobs/no-such-job/cancel", nil)
		code405, _ := reqJSON(http.MethodGet, *apiBase+"/api/jobs/"+v.ID+"/cancel", nil)
		if kerr != nil {
			check(name, false, "等击杀 cancelled: "+kerr.Error())
			return
		}
		check(name, cancelAccepted && killed.Status == "cancelled" && againOK &&
			codeGhost == 404 && code405 == 405,
			fmt.Sprintf("running 取消=%d 击杀=cancelled（%s）再取消=%d（already finished） ghost=%d GET cancel=%d",
				codeC, truncate(killed.ID, 12), cAgain, codeGhost, code405))
	}()

	// ---- W10 multi-target fan-out (M2b) ----
	func() {
		name := "W10 扇出成功：双台顺序执行 run success/逐台快照/台账按台独立"
		wfID := wfCreate("wf-acc-fanout-ok", []map[string]interface{}{
			stepFan("fan-both", []string{*agentA1, *agentA2}, "echo FAN-OK && uptime", nil),
		})
		run, raw := wfRun(wfID)
		saveEV("run-W10.json", raw)
		final, err := pollRun(run.ID, func(rv *runView) bool { return isRunTerminal(rv.Status) }, 90*time.Second)
		if err != nil {
			check(name, false, "轮询 run: "+err.Error())
			return
		}
		saveEV("final-W10.json", mustJSON(final))
		ok := false
		detail := ""
		if len(final.Steps) != 1 {
			detail = fmt.Sprintf("步数=%d（want 1）", len(final.Steps))
		} else if len(final.Steps[0].Targets) != 2 {
			detail = "逐台快照形状异常: " + string(mustJSON(final.Steps[0].Targets))
		} else {
			tg := final.Steps[0].Targets
			jobs, jerr := jobsByRun(run.ID)
			ok = final.Status == "success" && final.Steps[0].Status == "success" &&
				tg[0].AgentID == *agentA1 && tg[1].AgentID == *agentA2 &&
				tg[0].Status == "success" && tg[1].Status == "success" &&
				tg[0].JobID != "" && tg[1].JobID != "" && tg[0].JobID != tg[1].JobID &&
				jerr == nil && len(jobs) == 2
			detail = fmt.Sprintf("status=%s 逐台[%s=%s,%s=%s] 台账=%d 条（jobId 独立=%v）",
				final.Status, tg[0].AgentID, tg[0].Status, tg[1].AgentID, tg[1].Status,
				len(jobs), tg[0].JobID != tg[1].JobID)
		}
		check(name, ok, detail)
	}()

	// ---- W10b fan-out fail-stop (F3) ----
	func() {
		name := "W10b 扇出失败停：首台 exit 3 → run failed/次台 pending 无 Job"
		wfID := wfCreate("wf-acc-fanout-fail", []map[string]interface{}{
			stepFan("fan-fail", []string{*agentA1, *agentA2}, "exit 3", nil),
		})
		run, _ := wfRun(wfID)
		final, err := pollRun(run.ID, func(rv *runView) bool { return isRunTerminal(rv.Status) }, 90*time.Second)
		if err != nil {
			check(name, false, "轮询 run: "+err.Error())
			return
		}
		saveEV("final-W10b.json", mustJSON(final))
		ok := false
		detail := ""
		if len(final.Steps) != 1 || len(final.Steps[0].Targets) != 2 {
			detail = "快照形状异常: " + string(mustJSON(final.Steps))
		} else {
			tg := final.Steps[0].Targets
			jobs, jerr := jobsByRun(run.ID)
			ok = final.Status == "failed" && final.Steps[0].Status == "failed" &&
				tg[0].Status == "failed" && tg[0].StopReason == "failed" &&
				tg[1].Status == "pending" && tg[1].JobID == "" &&
				jerr == nil && len(jobs) == 1 // the second host was never dispatched (advancement stopped)
			detail = fmt.Sprintf("status=%s 逐台[%s/%s,%s] 台账=%d 条（次台无 Job）",
				final.Status, tg[0].Status, tg[0].StopReason, tg[1].Status, len(jobs))
		}
		check(name, ok, detail)
	}()

	// ---- W10c fan-out ghost mixed in (F8 per-host validation, extends W7) ----
	func() {
		name := "W10c 扇出 ghost 混入：503 不建 run"
		wfID := wfCreate("wf-acc-fanout-ghost", []map[string]interface{}{
			stepFan("fan-ghost", []string{*agentA1, *ghostID}, "echo never", nil),
		})
		code, raw := reqJSON(http.MethodPost, *apiBase+"/api/workflows/"+wfID+"/run", nil)
		n, cerr := wfRunsCount(wfID)
		check(name, code == http.StatusServiceUnavailable && cerr == nil && n == 0,
			fmt.Sprintf("run=%d（want 503）台账=%d 条（不落幽灵 run）: %s",
				code, n, truncate(string(raw), 120)))
	}()

	// ---- W11 step variable passing (M2a) ----
	func() {
		name := "W11 变量传递：后步命令 server 侧解析前步输出/定义留模板原文（M2a V3/V6）"
		steps := []map[string]interface{}{
			step("s1-scan", *agentA1, "echo VAR-MARKER-7f3a", nil),
			step("s2-report", *agentA1, `printf 'got=%s' "{{steps.s1-scan.output}}"`, nil),
		}
		wfID := wfCreate("wf-acc-vars", steps)
		run, raw := wfRun(wfID)
		saveEV("run-W11.json", raw)
		final, err := pollRun(run.ID, func(rv *runView) bool { return isRunTerminal(rv.Status) }, 90*time.Second)
		if err != nil {
			check(name, false, "轮询 run: "+err.Error())
			return
		}
		saveEV("final-W11.json", mustJSON(final))
		if len(final.Steps) != 2 || final.Steps[1].JobID == "" {
			check(name, false, "步骤快照形状异常: "+string(mustJSON(final.Steps)))
			return
		}
		_, jraw := reqJSON(http.MethodGet, *apiBase+"/api/jobs/"+final.Steps[1].JobID, nil)
		s2, jerr := parseJob(jraw)
		if jerr != nil {
			check(name, false, jerr.Error())
			return
		}
		cmd, _ := s2.Parameters["command"].(string)
		// the definition file keeps the template text (snapshot-is-truth: the resolved result lands only in that step's Job row)
		_, draw := reqJSON(http.MethodGet, *apiBase+"/api/workflows/"+wfID, nil)
		var def struct {
			Steps []struct {
				Parameters map[string]interface{} `json:"parameters"`
			} `json:"steps"`
		}
		defOK := json.Unmarshal(draw, &def) == nil && len(def.Steps) == 2
		if defOK {
			defCmd, _ := def.Steps[1].Parameters["command"].(string)
			defOK = strings.Contains(defCmd, "{{steps.s1-scan.output}}")
		}
		resolved := final.Status == "success" && final.Steps[0].Status == "success" &&
			cmd != "" && !strings.Contains(cmd, "{{") &&
			strings.Contains(cmd, "VAR-MARKER-7f3a") &&
			strings.Contains(s2.Output, "got=VAR-MARKER-7f3a")
		check(name, resolved && defOK,
			fmt.Sprintf("run=%s s2 命令含标记=%v 无模板=%v 输出含拼接=%v 定义留原文=%v",
				final.Status, strings.Contains(cmd, "VAR-MARKER-7f3a"),
				!strings.Contains(cmd, "{{"), strings.Contains(s2.Output, "got=VAR-MARKER-7f3a"), defOK))
	}()

	ev("=== 汇总：PASS=%d FAIL=%d（%s） ===", passes, fails, time.Now().Format(time.RFC3339))
	if fails > 0 {
		os.Exit(1)
	}
}

// mustJSON serializes a scenario view into evidence (falls back to a placeholder on failure, never blocks the main flow)
func mustJSON(v interface{}) []byte {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return []byte("{}")
	}
	return b
}
