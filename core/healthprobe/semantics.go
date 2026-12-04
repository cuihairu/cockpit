package healthprobe

// Semantics are the probe semantics (mirrors k8s probe terminology, the same
// three semantics as croupier agent-core §6.1):
//   - Liveness (alive): is it itself alive -- decided by a threshold state machine; the failure consequence
//     (self-healing restart) belongs to the caller;
//   - Readiness (dependency ready): are the dependencies ready -- its decision shares the same
//     state machine as Liveness; the failure consequence (alert only, no action) belongs to the caller;
//   - Heartbeat (periodic heartbeat): only records, never classifies -- no state transitions, no window; it answers
//     "the most recent alive moment" (Snapshot.LastOK); fault judgment is left to the caller based on LastOK freshness.
//
// Within core, Liveness and Readiness behave identically when judging (the consequences both live in the caller); the difference
// is only recorded alongside the window -- when looking back at "in what period was the service unavailable" it can tell which semantic made the call.
type Semantics string

const (
	SemLiveness  Semantics = "liveness"
	SemReadiness Semantics = "readiness"
	SemHeartbeat Semantics = "heartbeat"
)

// judging: the heartbeat semantic does not judge (no transitions, no window); the other two semantics share the threshold state machine.
func (s Semantics) judging() bool { return s != SemHeartbeat }
