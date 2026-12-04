// Package liveness implements the out-of-band liveness layer (OpenWrt bootstrap node design piece B):
// it independently probes a target via ARP/ICMP/TCP, emitting "present/absent/unknown" rather than a
// boolean (same discipline as OOB three-state: failure to detect ≠ non-existence); the three sources fail
// independently. Semantic boundary: it only answers "present at the network layer", never service health (that is healthprobe).
package liveness

import (
	"context"
	"time"
)

// DefaultTimeout is the default per-source probe timeout.
const DefaultTimeout = 2 * time.Second

// Verdict is a three-state verdict.
type Verdict string

const (
	// VerdictUnknown: unknown - probe failed or no evidence (failure to detect ≠ non-existence).
	VerdictUnknown Verdict = "unknown"
	// VerdictPresent: present - there is explicit presence evidence (ARP neighbor entry, ICMP reply,
	// TCP connectivity, or an explicit rejection by the target host).
	VerdictPresent Verdict = "present"
	// VerdictAbsent: absent - there is explicit absence evidence. The current three sources never produce
	// this state (failure to detect ≠ non-existence); it is reserved for future sources with active re-checks.
	VerdictAbsent Verdict = "absent"
)

// Source is a single-source verdict (attributable origin; Detail records only the evidence description, no sensitive data).
type Source struct {
	Verdict Verdict `json:"verdict"`
	Detail  string  `json:"detail,omitempty"`
}

// Report is a single-target three-source verdict.
type Report struct {
	IP   string `json:"ip"`
	ARP  Source `json:"arp"`
	ICMP Source `json:"icmp"`
	TCP  Source `json:"tcp"`
	At   int64  `json:"at"` // verdict timestamp (unix seconds)
}

// Options are probe parameters: Ports is the TCP source's probe port list (empty makes the TCP source report unknown).
type Options struct {
	Timeout time.Duration
	Ports   []int
}

// Probe runs the three independent sources on one target: any source failing does not affect the others, each source carries its own three-state.
func Probe(ctx context.Context, ip string, opts Options) Report {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return Report{
		IP:   ip,
		ARP:  probeARP(ip),
		ICMP: probeICMP(ctx, ip, timeout),
		TCP:  probeTCP(ctx, ip, opts.Ports, timeout),
		At:   time.Now().Unix(),
	}
}
