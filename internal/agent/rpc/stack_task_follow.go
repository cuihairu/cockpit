package rpc

import (
	"fmt"
	"sync"
	"time"
)

// ============ Stack task log streaming push (P2 ②) ============
//
// Deploy task logs originally had only the task.get polling route (web pulled the full buffer every 2s).
// This reuses the same channel as log tailing (logs-design.md F4 architecture): the agent pushes cappedBuffer
// increments through proxy_data (proxyId="stacktask:<followId>"); after the task reaches terminal state
// proxy_close (reason=terminal state) wraps up. The server responds with an NDJSON stream; the web opens
// follow during the task run in place of polling.

const (
	// stackTaskFollowProxyPrefix proxyId prefix for follow data
	stackTaskFollowProxyPrefix = "stacktask:"
	// stackTaskFollowMaxActive agent-side concurrent follow limit (the server side has its own quota)
	stackTaskFollowMaxActive = 8
	// stackTaskFollowTick interval for polling the buffer increments (deploy output is a low-frequency line stream; 300ms is smooth enough)
	stackTaskFollowTick = 300 * time.Millisecond
)

// taskFollowSession is an in-progress task log follow
type taskFollowSession struct {
	id       string
	taskID   string
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
	once     sync.Once
	// closeFn idempotent wrap-up: unregister the session + proxy_close (reason)
	closeFn func(reason string)
}

// SetSender injects the data push-back function (providers.go wiring; follow errors when not injected)
func (p *StackProvider) SetSender(fn func(proxyID string, data []byte)) {
	p.mu.Lock()
	p.taskSender = fn
	p.mu.Unlock()
}

// SetCloser injects the wrap-up function (proxy_close)
func (p *StackProvider) SetCloser(fn func(proxyID, reason string)) {
	p.mu.Lock()
	p.taskCloser = fn
	p.mu.Unlock()
}

// FollowTask handles stack.task.follow: validate the task exists → start an incremental push goroutine.
// Following a finished task is allowed: backfill the full log first, then immediately the proxy_close terminal frame.
func (p *StackProvider) FollowTask(params map[string]interface{}) (interface{}, error) {
	p.mu.Lock()
	sender, closer := p.taskSender, p.taskCloser
	p.mu.Unlock()
	if sender == nil || closer == nil {
		return nil, fmt.Errorf("stack task follow not available")
	}
	taskID := paramString(params, "taskId")
	followID := paramString(params, "followId")
	if taskID == "" || followID == "" || len(followID) > 128 {
		return nil, fmt.Errorf("taskId and followId required")
	}

	p.mu.Lock()
	task, ok := p.tasks[taskID]
	if !ok {
		p.mu.Unlock()
		return nil, fmt.Errorf("task not found: %s", taskID)
	}
	// Same-followId override: the old session may still be held by a pump. First deregister and stop the old stop,
	// then wait outside the lock for the pump to exit (done closes) — closeFn needs p.mu, so waiting under the lock
	// would deadlock. When done, create a new session, avoiding two pumps concurrently streaming to the same proxyId
	// (unbounded duplicate pumps and duplicate proxy_data, G4).
	// The capacity check comes after the replacement check: a same-followId override adds no active count, and when full
	// replacement is still allowed (consistent with logs_follow.go G9 "replacement doesn't count toward capacity").
	old := p.taskFollows[followID]
	if old == nil && len(p.taskFollows) >= stackTaskFollowMaxActive {
		p.mu.Unlock()
		return nil, fmt.Errorf("too many active task follows (max %d)", stackTaskFollowMaxActive)
	}
	if old != nil {
		delete(p.taskFollows, followID)
	}
	sess := &taskFollowSession{id: followID, taskID: taskID, stop: make(chan struct{}), done: make(chan struct{})}
	sess.closeFn = func(reason string) {
		sess.once.Do(func() {
			p.mu.Lock()
			// Delete only itself: after a same-followId new session overrides, a late close from the old session doesn't mis-delete
			if cur := p.taskFollows[followID]; cur == sess {
				delete(p.taskFollows, followID)
			}
			p.mu.Unlock()
			closer(stackTaskFollowProxyPrefix+followID, reason)
		})
	}
	p.taskFollows[followID] = sess
	p.mu.Unlock()

	// Stop the old pump outside the lock and wait for it to exit. If the old session holds p.mu while streaming/wrapping up, waiting
	// does not hold the lock; done closes when the pump exits (terminal state or stop).
	if old != nil {
		old.stopOnce.Do(func() { close(old.stop) })
		<-old.done
	}

	go p.pumpTaskLog(sess, task, sender)
	return map[string]interface{}{"followId": followID}, nil
}

// pumpTaskLog incrementally pushes the task log: diff snapshots for new bytes and push them; wrap up after the task reaches terminal state.
// cappedBuffer keeps only the tail stackLogLimit bytes — after truncation the snapshot gets shorter, so roll
// back offset and resend the full snapshot (tail-buffer semantics; duplicate segments are accepted).
func (p *StackProvider) pumpTaskLog(sess *taskFollowSession, task *stackTask, sender func(string, []byte)) {
	proxyID := stackTaskFollowProxyPrefix + sess.id
	offset := 0
	for {
		p.mu.Lock()
		status := task.Status
		snap := task.Log.String()
		p.mu.Unlock()
		if len(snap) < offset {
			offset = 0
		}
		if len(snap) > offset {
			sender(proxyID, []byte(snap[offset:]))
			offset = len(snap)
		}
		if status != stackTaskRunning {
			sess.closeFn(status)
			close(sess.done)
			return
		}
		select {
		case <-sess.stop:
			sess.closeFn("stopped")
			close(sess.done)
			return
		case <-time.After(stackTaskFollowTick):
		}
	}
}

// StopTaskFollow handles stack.task.follow.stop
func (p *StackProvider) StopTaskFollow(params map[string]interface{}) (interface{}, error) {
	followID := paramString(params, "followId")
	if followID == "" {
		return nil, fmt.Errorf("followId required")
	}
	p.mu.Lock()
	sess := p.taskFollows[followID]
	p.mu.Unlock()
	if sess == nil {
		return nil, fmt.Errorf("follow not found: %s", followID)
	}
	// Wake the pump's stop branch to make it exit (closeFn only deregisters + notifies the server,
	// it doesn't stop the pump — without closing stop it would spin until the task's terminal state)
	sess.stopOnce.Do(func() { close(sess.stop) })
	sess.closeFn("stopped")
	return map[string]interface{}{"stopped": true}, nil
}
