// Package crash crash-collection placeholder (agent-core ① common capability layer): it only lands the event model and
// the reporting contract as placeholders, with no collection implemented -- the tiered plan (panic hooks / signal stack dumps / core dump sanitization
// upload) is scheduled in a separate batch after research (following the croupier crash-capture-survey cadence). The event model
// is fixed first to avoid flipping the caller contract in later batches.
package crash

import "time"

// Event is one crash/abnormal-exit event (fields are placeholders, filled in by the collection implementation batch; aligned with
// the exit-semantics contract -- a graceful exit does not produce this event, only a crash/hard kill does).
type Event struct {
	Kind       string    // panic / signal / watchdog …
	Message    string    // first-line error message
	Stack      []byte    // call-stack snapshot (sanitization is the implementation batch's job)
	OccurredAt time.Time // event moment
}

// Reporter is the crash event reporting contract: the assembly of local persistence + unified
// upstream is decided by the implementation batch; core only defines the direction (an implementation may use report.Upstream internally).
type Reporter interface {
	Report(Event)
}
