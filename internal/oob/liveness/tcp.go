package liveness

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// dialTCP is the TCP probe injection point: by default net.Dialer with a timeout; close once connected (the probe does not hold the connection).
var dialTCP = func(ctx context.Context, addr string, timeout time.Duration) error {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return conn.Close()
}

// isRefused connection refused (the target replied with RST): this proves the host is alive at the network layer,
// it is just that nothing listens on that port (a service-plane issue for healthprobe, which does not affect the presence verdict).
func isRefused(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	// Fallback for platform differences / injected stub error strings: the kernel errno is already in the error-chain text.
	return strings.Contains(err.Error(), "connection refused")
}

// probeTCP tries each port in turn: any port reachable → present; any port explicitly refused by the target
// (RST) → present (host alive); all timeouts/unreachable → unknown.
func probeTCP(ctx context.Context, ip string, ports []int, timeout time.Duration) Source {
	if len(ports) == 0 {
		return Source{Verdict: VerdictUnknown, Detail: "tcp: no ports configured"}
	}
	for _, port := range ports {
		addr := net.JoinHostPort(ip, strconv.Itoa(port))
		err := dialTCP(ctx, addr, timeout)
		switch {
		case err == nil:
			return Source{Verdict: VerdictPresent, Detail: fmt.Sprintf("tcp %d connected", port)}
		case isRefused(err):
			return Source{Verdict: VerdictPresent, Detail: fmt.Sprintf("tcp %d refused (host alive)", port)}
		}
	}
	return Source{Verdict: VerdictUnknown, Detail: "tcp: no evidence"}
}
