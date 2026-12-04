package rpc

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Real-time log tailing (see logs-design.md F1-F3): logs.follow.start launches a
// journalctl -f / docker logs -f follow process, lines are pushed back to the server via
// sender (proxy_data, proxyId="logs:<followId>", isomorphic with the terminal prefix pattern);
// termination uniformly sends proxy_close via closer. Caps keep the WS and browser from flooding.

// execCommandContext injectable (tests cover the StdoutPipe-failure defensive branch)
var execCommandContext = exec.CommandContext

const (
	// logsFollowMaxBytes cumulative output cap per session (stop on reaching it)
	logsFollowMaxBytes = 4 << 20
	// logsFollowMaxActive cap on simultaneously active follow sessions
	logsFollowMaxActive = 16
	// logsFollowLineMax per-line cap (bufio.Scanner buffer, aligned with the query line boundary)
	logsFollowLineMax = 1 << 20
	// logsFollowProxyPrefix proxyId prefix for follow data
	logsFollowProxyPrefix = "logs:"
)

// logsFollowTimeout session timeout, guards against zombie follow processes (journalctl -f
// stays resident for ended/nonexistent units, timeout is the only fallback exit). Behavior-neutral
// var injection point: tests shorten the timeout to verify the timeout → CommandContext kill →
// closeFn("exited") path (stdinPipeFn / serverBackupNow precedent), production is always 10 minutes.
var logsFollowTimeout = 10 * time.Minute

// LogsSender pushes follow data back (injected at agent assembly, wraps proxy_data sends)
type LogsSender func(proxyID string, data []byte)

// LogsCloser follow termination notification (wraps proxy_close sends, reason passed through)
type LogsCloser func(proxyID string, reason string)

// logsFollowSession one follow session
type logsFollowSession struct {
	id      string
	cancel  context.CancelFunc
	closeFn func(reason string) // idempotent termination: kill process + notify server once
	once    sync.Once
}

// follow extension fields of LogsProvider (initialized in NewLogsProvider)
type followState struct {
	mu      sync.Mutex
	sender  LogsSender
	closer  LogsCloser
	follows map[string]*logsFollowSession
}

// SetSender injects the data push-back function (follow.start errors if not injected)
func (p *LogsProvider) SetSender(fn LogsSender) {
	p.fs.mu.Lock()
	defer p.fs.mu.Unlock()
	p.fs.sender = fn
}

// SetCloser injects the termination notification function
func (p *LogsProvider) SetCloser(fn LogsCloser) {
	p.fs.mu.Lock()
	defer p.fs.mu.Unlock()
	p.fs.closer = fn
}

// logsFollowParams follow.start params (F1 flat: {followId, type, source, tail, grep};
// since is meaningless — -f naturally starts from now, backfill is handled by tail, so it is not accepted)
type logsFollowParams struct {
	FollowID string `json:"followId"`
	Type     string `json:"type"`
	Source   string `json:"source"`
	Tail     int    `json:"tail"`
	Grep     string `json:"grep"`
}

// FollowStart handles logs.follow.start (F1/F2/F3): validate → cap checks →
// launch the follow process → goroutine line-scan pushing. A successful start return means pushing has begun.
func (p *LogsProvider) FollowStart(params map[string]interface{}) (interface{}, error) {
	p.fs.mu.Lock()
	sender, closer := p.fs.sender, p.fs.closer
	p.fs.mu.Unlock()
	if sender == nil || closer == nil {
		return nil, fmt.Errorf("log follow not available")
	}

	b, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("bad follow params: %w", err)
	}
	var fp logsFollowParams
	if err := json.Unmarshal(b, &fp); err != nil {
		return nil, fmt.Errorf("bad follow params: %w", err)
	}
	// reuse the query validation (tail/grep/source follow the same rules)
	q := &LogsQuery{Type: fp.Type, Source: fp.Source, Tail: fp.Tail, Grep: fp.Grep}
	if err := q.validate(); err != nil {
		return nil, err
	}
	followID := fp.FollowID
	if followID == "" || len(followID) > 128 || strings.ContainsAny(followID, " \t\r\n") {
		return nil, fmt.Errorf("followId required")
	}

	p.fs.mu.Lock()
	// replacing an old session with the same followId does not bump the active count: reject only when
	// the ID is absent and the cap is reached (G9). The old session closes outside the lock, avoiding a misjudged over-cap.
	_, replacing := p.fs.follows[followID]
	if !replacing && len(p.fs.follows) >= logsFollowMaxActive {
		p.fs.mu.Unlock()
		return nil, fmt.Errorf("too many active log follows (max %d)", logsFollowMaxActive)
	}
	var old *logsFollowSession
	if prev, exists := p.fs.follows[followID]; exists {
		old = prev
	}
	p.fs.mu.Unlock()
	if old != nil {
		old.closeFn("replaced")
	}

	ctx, cancel := context.WithTimeout(context.Background(), logsFollowTimeout)
	cmd, outPipe, err := p.followCmdFn(ctx, q)
	if err != nil {
		cancel()
		return nil, err
	}

	sess := &logsFollowSession{id: followID, cancel: cancel}
	sess.closeFn = func(reason string) {
		sess.once.Do(func() {
			cancel() // kill process (CommandContext)
			p.fs.mu.Lock()
			// delete only itself: after the same followId is overwritten by a new session, a late close from the old session must not remove the new one
			if p.fs.follows[followID] == sess {
				delete(p.fs.follows, followID)
			}
			p.fs.mu.Unlock()
			closer(logsFollowProxyPrefix+followID, reason)
		})
	}
	p.fs.mu.Lock()
	p.fs.follows[followID] = sess
	p.fs.mu.Unlock()

	go p.pumpFollow(sess, cmd, outPipe, q.Grep, sender)
	return map[string]interface{}{"followId": followID}, nil
}

// startFollowCmd builds and starts the follow command (F2): journalctl -f / docker logs -f,
// tail-line backfill is done by the command's own arguments
func startFollowCmd(ctx context.Context, q *LogsQuery) (*exec.Cmd, *bufio.Reader, error) {
	var cmd *exec.Cmd
	if q.Type == "systemd" {
		cmd = execCommandContext(ctx, "journalctl",
			"-f", "-n", strconv.Itoa(q.Tail), "-o", "short-iso", "-q", "-u", q.Source)
	} else {
		cmd = execCommandContext(ctx, "docker",
			"logs", "-f", "--tail", strconv.Itoa(q.Tail), "--timestamps", q.Source)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("stdout pipe: %w", err)
	}
	cmd.Stderr = nil // errors go through process exit + close notification, not mixed into the data stream
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("start %s follow: %w", q.Type, err)
	}
	return cmd, bufio.NewReaderSize(stdout, 64*1024), nil
}

// pumpFollow line scan → grep filter → cap check → push; every exit path goes through closeFn uniformly
func (p *LogsProvider) pumpFollow(sess *logsFollowSession, cmd *exec.Cmd, out *bufio.Reader, grep string, sender LogsSender) {
	defer func() {
		_ = cmd.Wait()
	}()
	proxyID := logsFollowProxyPrefix + sess.id
	var total int
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 0, 64*1024), logsFollowLineMax)
	for scanner.Scan() {
		line := scanner.Text()
		if grep != "" && !strings.Contains(line, grep) {
			continue
		}
		total += len(line) + 1
		if total > logsFollowMaxBytes {
			sess.closeFn("limit")
			return
		}
		sender(proxyID, []byte(line+"\n"))
	}
	// process exit (container stopped / journal ended) / timeout / stop kill all land here;
	// the stop path has already sent close via closeFn (once idempotent), other paths send it here
	sess.closeFn("exited")
}

// FollowStop handles logs.follow.stop: kill process + notify (idempotent)
func (p *LogsProvider) FollowStop(params map[string]interface{}) (interface{}, error) {
	followID, _ := params["followId"].(string)
	if followID == "" {
		return nil, fmt.Errorf("followId required")
	}
	p.fs.mu.Lock()
	sess := p.fs.follows[followID]
	p.fs.mu.Unlock()
	if sess != nil {
		sess.closeFn("stopped")
	}
	// a nonexistent followId is an idempotent success (stop may arrive first in a race with the process's own exit)
	return map[string]interface{}{"stopped": true}, nil
}
