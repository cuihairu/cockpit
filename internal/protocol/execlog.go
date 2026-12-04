package protocol

// execlog execution-trail wire contract (agent-core architecture §2 capability 8): each agent-side
// execution (service/job/file/backup…) produces one ExecLogEntry on completion, batched and
// sent up with the exec_log message; the server collects them into the audit table (username=cockpit-agent).
// The type lives in protocol per the single wire-contract principle——construction (agent) and collection (server)
// share one structure, rather than each side hand-rolling its own map assembly.

// ExecLogEntry a single execution trail.
type ExecLogEntry struct {
	// ID the agent-generated unique execution identifier (ring dedup / troubleshooting reconciliation).
	ID string `json:"id"`
	// Time the execution completion moment (Unix seconds).
	Time int64 `json:"time"`
	// Provider the execution surface (service/job/file/backup…), lands in the audit Resource column.
	Provider string `json:"provider"`
	// Action the action (restart/write/delete/run…).
	Action string `json:"action"`
	// Target the target (unit/path/task ID…); empty falls back to execId on the server.
	Target string `json:"target,omitempty"`
	// Status success / failure.
	Status string `json:"status"`
	// Error the failure summary (empty on success; the agent side truncates).
	Error string `json:"error,omitempty"`
	// DurationMs the execution duration.
	DurationMs int64 `json:"durationMs,omitempty"`
	// Params the input-argument summary (after the caller sanitizes it; credential-class arguments must not enter).
	Params map[string]string `json:"params,omitempty"`
}

// execution status values (aligned with the server audit Status column's success/failure).
const (
	ExecStatusSuccess = "success"
	ExecStatusFailure = "failure"
)

// ExecLogPayload exec_log message payload: a batch of trails. An empty batch is legal (no-op).
type ExecLogPayload struct {
	Entries []ExecLogEntry `json:"entries"`
}

// DecodeExecLog parses the execution-trail report.
func DecodeExecLog(msg *Message) (ExecLogPayload, error) {
	return DecodePayload[ExecLogPayload](msg)
}
