package liveness

import (
	"context"
	"os/exec"
	"strconv"
	"time"
)

// pingHost is the ICMP probe injection point: by default it invokes the system ping (compatible with BusyBox ping's arguments,
// usable on OpenWrt). Once tests inject a stub, zero real packets are sent.
var pingHost = func(ctx context.Context, ip string, timeout time.Duration) error {
	secs := int64(timeout.Seconds())
	if secs < 1 {
		secs = 1
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "ping", "-c", "1", "-W", strconv.FormatInt(secs, 10), ip).Run()
}

// probeICMP decides presence from the ICMP reply: echo reply → present; timeout/unreachable/no
// ping binary → unknown (no reply does not mean the host is down, see the three-state discipline).
func probeICMP(ctx context.Context, ip string, timeout time.Duration) Source {
	if err := pingHost(ctx, ip, timeout); err != nil {
		return Source{
			Verdict: VerdictUnknown,
			Detail:  "icmp: no echo reply",
		}
	}
	return Source{Verdict: VerdictPresent, Detail: "icmp echo reply"}
}
