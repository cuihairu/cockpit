package cloud

import (
	"fmt"
	"time"
)

// NewOperation builds a pending operation. The ID is a deterministic concatenation of the kind and the vendor request ID,
// introducing no random source (the same cloud operation keeps one ID across retries/persistence).
func NewOperation(kind OperationKind, vendorRequestID string, now time.Time) Operation {
	return Operation{
		ID:              OperationID(string(kind), vendorRequestID),
		Kind:            kind,
		VendorRequestID: vendorRequestID,
		Status:          OperationPending,
		UpdatedAt:       now,
	}
}

// OperationID is a deterministic concatenation of the kind and the vendor request ID, introducing no random source (the same cloud
// operation keeps one ID across retries/persistence). The persistence layer reuses the same rule, so operation IDs stay unchanged after restart.
func OperationID(kind, vendorRequestID string) string {
	return fmt.Sprintf("%s-%s", kind, vendorRequestID)
}

// IsTerminal reports whether the status is terminal.
func (o Operation) IsTerminal() bool {
	return o.Status == OperationSucceeded || o.Status == OperationFailed
}

// WithStatus advances the status. Legal transitions: pending → running, running → succeeded|failed.
// Terminal states refuse further driving; any other combination is an illegal transition. The errors are vendor-agnostic orchestration-layer errors.
func (o Operation) WithStatus(next OperationStatus, now time.Time) (Operation, error) {
	if o.IsTerminal() {
		return o, fmt.Errorf("cloud: operation %s in terminal state %s cannot transition to %s", o.ID, o.Status, next)
	}
	if !allowedTransition(o.Status, next) {
		return o, fmt.Errorf("cloud: operation %s cannot transition from %s to %s", o.ID, o.Status, next)
	}
	advanced := o
	advanced.Status = next
	advanced.UpdatedAt = now
	return advanced, nil
}

// allowedTransition enumerates the legal transition edges.
func allowedTransition(from, to OperationStatus) bool {
	switch from {
	case OperationPending:
		return to == OperationRunning
	case OperationRunning:
		return to == OperationSucceeded || to == OperationFailed
	default:
		return false
	}
}

// MarkSucceeded advances to succeeded and records the resource ID (create scenario).
// Vendor error text is kept verbatim here; this method only performs orchestration-layer state advancement.
func (o Operation) MarkSucceeded(nativeID string, now time.Time) (Operation, error) {
	done, err := o.WithStatus(OperationSucceeded, now)
	if err != nil {
		return o, err
	}
	done.NativeID = nativeID
	return done, nil
}

// MarkFailed advances to failed and keeps the vendor error text verbatim (no swallowing, no translation).
func (o Operation) MarkFailed(vendorError string, now time.Time) (Operation, error) {
	failed, err := o.WithStatus(OperationFailed, now)
	if err != nil {
		return o, err
	}
	failed.Error = vendorError
	return failed, nil
}
