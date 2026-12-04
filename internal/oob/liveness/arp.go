package liveness

import (
	"os"
	"strings"
)

// procNetARP is the Linux kernel neighbor table view.
const procNetARP = "/proc/net/arp"

// Neighbor is a neighbor table entry.
type Neighbor struct {
	IP    string
	MAC   string
	State string // complete / incomplete
	Dev   string
}

// readNeighbors is the neighbor table read injection point: by default it reads /proc/net/arp (Linux). Tests inject
// a temp file so they do not depend on the CI machine's neighbor table contents.
var readNeighbors = func() ([]Neighbor, error) {
	return readARPFile(procNetARP)
}

// readARPFile parses the /proc/net/arp shape: one header line + the "IP type flags MAC mask device"
// six columns; flags 0x0 or an all-zero MAC means the entry is unresolved (incomplete).
func readARPFile(path string) ([]Neighbor, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := []Neighbor{}
	for _, line := range strings.Split(string(data), "\n")[1:] { // skip the header
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		mac := strings.TrimSpace(fields[3])
		state := "complete"
		if mac == "00:00:00:00:00:00" {
			mac = ""
		}
		if fields[2] == "0x0" {
			state = "incomplete"
		}
		out = append(out, Neighbor{IP: fields[0], MAC: mac, State: state, Dev: fields[5]})
	}
	return out, nil
}

// probeARP judges presence from the neighbor table: an entry with a MAC → present (a cached state is likewise evidence of presence);
// no entry, an unresolved entry, or an unreadable table → unknown (not detectable ≠ not present).
func probeARP(ip string) Source {
	neighbors, err := readNeighbors()
	if err != nil {
		return Source{Verdict: VerdictUnknown, Detail: "arp: neighbor table unavailable"}
	}
	for _, n := range neighbors {
		if n.IP != ip {
			continue
		}
		if n.MAC == "" {
			return Source{Verdict: VerdictUnknown, Detail: "arp: entry incomplete"}
		}
		return Source{
			Verdict: VerdictPresent,
			Detail:  "arp " + n.State + " " + n.MAC + " on " + n.Dev,
		}
	}
	return Source{Verdict: VerdictUnknown, Detail: "arp: no neighbor entry"}
}
