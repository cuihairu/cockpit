package healthprobe

import "time"

// windowCapacity is the retention cap of closed fault windows per target: prevents memory bloat on long runs;
// longer lookback is the storage layer's job (server side), the probe keeps only the recent ones.
const windowCapacity = 64

// Window is one service-unavailability interval (fault window, croupier system role probe semantics):
// opens on Healthy→Faulty (StartedAt), closes on Faulty→Healthy (EndedAt).
// A zero EndedAt means still faulty. The [StartedAt, EndedAt] interval is the
// lookback answer to "during what period was the service unavailable".
type Window struct {
	Target    string    `json:"target"`
	Semantics Semantics `json:"semantics,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt,omitempty"`
	LastError string    `json:"lastError"`
}

// pushClosed appends a closed window and maintains the ring capacity (drops the oldest).
func (g *Guard) pushClosed(w Window) {
	g.closed = append(g.closed, w)
	if len(g.closed) > windowCapacity {
		g.closed = g.closed[len(g.closed)-windowCapacity:]
	}
}
