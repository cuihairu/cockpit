package agent

import "sync"

// injectMu guards this package's test injection point vars (writers = same-package test injection and t.Cleanup/defer
// restore, readers = register/heartbeat/service-plane refresh and other background goroutines).
//
// Why a lock is mandatory: the lifecycle of background loops is not bound by Stop——Stop only cancels +
// closes the connection and the loop exits asynchronously; tests also start `go a.reconnect()` directly. Therefore test
// goroutine restore writes and in-flight register reads can race (CI race observed: cov_gaps2_test
// Cleanup writing publicIPEndpoints vs localip.go publicIP reads, main race leg
// went red once on 2026-11-08; reproduction is timing-dependent, local -count=10 may not trip it). Per-test
// "write before starting the goroutine, restore after exit" discipline cannot save in-flight
// goroutines leaking across tests, so the structure closes them off:
//
//   - writer injectSwap: atomically replaces and returns the old value, shared by injection and restore;
//   - reader injectRead: returns a value copy, **calls and I/O always happen outside the lock** (publicIP
//     has a 3s HTTP timeout, readSysFile/os.Stat touch the filesystem, never hold the lock across them).
//
// Usage (tests):
//
//	old := injectSwap(&target, v)
//	t.Cleanup(func() { injectSwap(&target, old) })
//
// Exceptions without the lock (evaluated as having no concurrent writes; read the top of inject.go before changing):
//   - package initialization assignments (before any goroutine);
//   - TestMain writes reconnectDelay/reconnectRetryDelay before m.Run(), after which
//     the process reads them only (see cov_agent_test.go TestMain comment).
//
// Outside these exceptions, bare reads/writes of this package's injection point vars are violations.
var injectMu sync.RWMutex

// injectSwap atomically replaces the injection point's current value and returns the old value (the only writer entry).
func injectSwap[T any](dst *T, v T) (old T) {
	injectMu.Lock()
	defer injectMu.Unlock()
	old, *dst = *dst, v
	return old
}

// injectRead reads a snapshot of the injection point's current value (the only reader entry). What is returned is a copy: func-typed
// injection points are called outside the lock (injectRead(&f)()), value-typed ones are used directly.
func injectRead[T any](dst *T) T {
	injectMu.RLock()
	defer injectMu.RUnlock()
	return *dst
}
