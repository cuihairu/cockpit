import '@testing-library/jest-dom/vitest'
import { afterAll, afterEach } from 'vitest'
import { act, cleanup, configure } from '@testing-library/react'

// Drain leftover tasks from the React scheduler: must share the same primitive as React (setImmediate,
// check-phase FIFO)—setTimeout(0) lands in the next loop's timers phase and may run
// before a pending setImmediate (the scheduling triggered by cleanup inside afterEach queues
// at the React queue tail), and leftover work leaks past jsdom teardown, triggering
// ReferenceError: window is not defined (reproduced on CI 2026-10-03).
// Two rounds: the first runs scheduling already queued when cleanup executes, the second catches what the first round's callbacks newly queue.
//
// 2026-10-27 CI hit the same error again (at the tail of react-dom-client's commit it schedules one more
// NormalPriority flushPassiveEffects task, schedulerEvent = window.event
// executes after teardown and triggers a ReferenceError): every link in render→commit→passive schedules
// a new task, so a fixed two hops can't catch chained scheduling. Switched to a loop drain: continuous N hops, covering chained
// scheduling depth (the React render chain measures no more than 5 hops in practice, N=8 leaves margin; each hop is sub-millisecond).
const DRAIN_ROUNDS = 8
const drainScheduler = () =>
  new Promise<void>((resolve) => {
    const si = (globalThis as { setImmediate?: (cb: () => void) => void }).setImmediate
    if (si) si(() => resolve())
    else setTimeout(() => resolve(), 0)
  })
const drainSchedulerDeep = async () => {
  for (let i = 0; i < DRAIN_ROUNDS; i++) await drainScheduler()
}

// antd form validation messages reach the DOM only after async-validator + a transition animation,
// the default 1s async timeout isn't enough under high concurrency, so widen it uniformly to 15s.
configure({ asyncUtilTimeout: 15000 })

// matchMedia: ProLayout/antd responsive components lack this API in jsdom
Object.defineProperty(window, 'matchMedia', {
  writable: true,
  value: (query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  }),
})

// jsdom doesn't support getComputedStyle with pseudo-elements (antd TextArea resize probe calls it),
// fall back to a no-pseudo-element signature to avoid flooding the virtual console.
const nativeGetComputedStyle = window.getComputedStyle.bind(window)
window.getComputedStyle = ((el: Element, pseudo?: string | null) =>
  pseudo ? { resize: 'none' } as CSSStyleDeclaration : nativeGetComputedStyle(el)) as typeof window.getComputedStyle

// ResizeObserver: jsdom has no implementation; GuacamoleModal's SSH size sync (window resize →
// size command → guacd computes columns/rows) depends on it. Register an observable stub: observe targets and callbacks are recorded
// in __resizeObservers, and tests trigger manually with window.__triggerResize(w, h).
interface RoStub {
  callback: ResizeObserverCallback
  targets: Set<Element>
  disconnected: boolean
}
const resizeObservers: RoStub[] = []
class ResizeObserverStub {
  private entry: RoStub
  constructor(callback: ResizeObserverCallback) {
    this.entry = { callback, targets: new Set(), disconnected: false }
    resizeObservers.push(this.entry)
  }
  observe(el: Element) {
    this.entry.targets.add(el)
  }
  unobserve(el: Element) {
    this.entry.targets.delete(el)
  }
  disconnect() {
    this.entry.targets.clear()
    this.entry.disconnected = true
  }
}
// configurable: TerminalModal and other test files do their own vi.stubGlobal('ResizeObserver'),
// a non-configurable stub would clobber them (Cannot redefine property)
Object.defineProperty(window, 'ResizeObserver', {
  writable: true,
  configurable: true,
  value: ResizeObserverStub,
})
Object.defineProperty(window, '__resizeObservers', {
  writable: true,
  configurable: true,
  value: resizeObservers,
})
Object.defineProperty(window, '__triggerResize', {
  writable: true,
  configurable: true,
  value: (width: number, height: number) => {
    let fired = 0
    for (const ro of resizeObservers) {
      if (ro.disconnected) continue
      for (const target of ro.targets) {
        ro.callback(
          [{ target, contentRect: { width, height } } as unknown as ResizeObserverEntry],
          {} as ResizeObserver,
        )
        fired += 1
      }
    }
    return fired
  },
})
afterEach(() => {
  resizeObservers.length = 0
})

// antd message/notification render attached to body, avoiding cross-case residue
// wrap the drain in act: the scheduler frame loop yields on a time budget (shouldYieldToHost), on slow machines
// the commit→passive continuation chain can exceed a fixed 8 hops, and leftover tasks leak past teardown
// triggering a window.event ReferenceError (proven on CI 2026-11-11). The act loop flushes until
// the scheduling queue is truly empty, depth no longer depends on a fixed hop count; the setImmediate drain covers non-React tasks.
afterEach(async () => {
  cleanup()
  document.body.innerHTML = ''
  await act(drainSchedulerDeep)
})

// File teardown (the last stop before environment teardown): after per-test
// draining and before teardown there may still be async callbacks newly queued into scheduling, so do one more round of deep drain here
afterAll(async () => {
  await act(drainSchedulerDeep)
})
