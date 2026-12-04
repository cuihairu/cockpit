package agent

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/cuihairu/cockpit/internal/oob/liveness"
)

// parseLivenessTargets parses the liveness target list: comma-separated IPs (the TCP probe
// port is given by -liveness-ports, avoiding "IP:port" ambiguity and IPv6 literal conflicts).
func parseLivenessTargets(input string) ([]liveness.Target, error) {
	out := []liveness.Target{}
	for _, part := range strings.Split(input, ",") {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		if net.ParseIP(item) == nil {
			return nil, fmt.Errorf("invalid liveness target %q: want an IP address", item)
		}
		out = append(out, liveness.Target{IP: item})
	}
	return out, nil
}

// parseLivenessPorts parses the port list: comma-separated, each 1..65535.
func parseLivenessPorts(input string) ([]int, error) {
	out := []int{}
	for _, part := range strings.Split(input, ",") {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		port, err := strconv.Atoi(item)
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("invalid liveness port %q: want 1..65535", item)
		}
		out = append(out, port)
	}
	return out, nil
}
