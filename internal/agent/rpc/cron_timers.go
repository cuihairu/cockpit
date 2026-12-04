package rpc

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// systemd timer read-only listing (see cron-design.md M3 D18-D20): does not use
// `systemctl list-timers` (its table columns vary by version); a two-phase stable API —
// list-unit-files first column for unit names, one show query for all properties, then
// blank-line-separated segment parsing (each segment carries its own Id=<unit>, attributed by Id, segments without Id skipped).

// timerPropShow the property subset of systemctl show (stable bus property names)
var timerPropShow = []string{
	"Id", "Description", "ActiveState", "UnitFileState",
	"LastTriggerUSec", "NextElapseUSecRealtime",
	"TimersCalendar", "TimersMonotonic",
}

// ListTimers lists system timer units (read-only): unit name + schedule verbatim + trigger times.
// Units whose show fails (e.g. template x@.timer) are listed by name only with empty properties, not fatal.
func (p *CronProvider) ListTimers() (interface{}, error) {
	ctx, cancel := context.WithTimeout(context.Background(), nginxTestTimeout)
	defer cancel()
	out, stderr, err := p.run(ctx, "systemctl", "list-unit-files", "--type=timer", "--no-legend")
	if err != nil {
		return nil, fmt.Errorf("systemctl list-unit-files: %s", commandErrSummary(stderr, err))
	}
	units := parseFirstColumn(string(out))
	if len(units) == 0 {
		return map[string]interface{}{"timers": []interface{}{}}, nil
	}

	// one show covers all units; failures like template units do not affect the stdout of other segments
	args := append([]string{"show", "--no-pager"}, units...)
	for _, prop := range timerPropShow {
		args = append(args, "-p", prop)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), nginxTestTimeout)
	defer cancel2()
	showOut, _, _ := p.run(ctx2, "systemctl", args...)
	props := parseSystemdShow(string(showOut))

	timers := make([]map[string]interface{}, 0, len(units))
	for _, u := range units {
		m := props[u]
		if m == nil {
			m = map[string]string{}
		}
		timers = append(timers, map[string]interface{}{
			"unit":          u,
			"description":   m["Description"],
			"schedule":      timerSchedule(m),
			"state":         m["ActiveState"],
			"unitFileState": m["UnitFileState"],
			"lastTrigger":   parseSystemdTime(m["LastTriggerUSec"]),
			"nextRun":       parseSystemdTime(m["NextElapseUSecRealtime"]),
		})
	}
	return map[string]interface{}{"timers": timers}, nil
}

// parseSystemdShow parses show output of multiple units: segments separated by blank lines, within
// a segment Key=Value, attributed to a unit by the segment's Id=; error segments (e.g. a template unit's
// "Failed to get properties: ...") contain no Id= and are skipped
func parseSystemdShow(out string) map[string]map[string]string {
	props := map[string]map[string]string{}
	for _, block := range strings.Split(out, "\n\n") {
		m := map[string]string{}
		id := ""
		for _, line := range strings.Split(block, "\n") {
			line = strings.TrimSpace(line)
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			for _, p := range timerPropShow {
				if k == p {
					m[k] = v
					if k == "Id" {
						id = v
					}
					break
				}
			}
		}
		if id != "" {
			props[id] = m
		}
	}
	return props
}

// timerSchedule schedule verbatim: TimersCalendar's OnCalendar= takes priority,
// otherwise joins the TimersMonotonic lines (each line one { OnBootUSec=15min ; ... })
func timerSchedule(m map[string]string) string {
	if v, ok := cutTimerValue(m["TimersCalendar"], "OnCalendar="); ok {
		return v
	}
	var parts []string
	for _, line := range strings.Split(m["TimersMonotonic"], "\n") {
		if v, ok := cutTimerKV(line, "On"); ok {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, " | ")
}

// cutTimerKV extracts the whole `K=v` segment starting at key (keeps the key name, up to ` ;`/` }`/end of string)
func cutTimerKV(s, key string) (string, bool) {
	i := strings.Index(s, key)
	if i < 0 {
		return "", false
	}
	rest := s[i:]
	end := len(rest)
	for j := 0; j < len(rest); j++ {
		if rest[j] == ';' || rest[j] == '}' {
			end = j
			break
		}
	}
	return strings.TrimSpace(rest[:end]), true
}

// cutTimerValue extracts the first value whose key is a prefix from a systemd structured
// property string `{ K1=v1 ; K2=v2 }` (up to ` ;` or ` }` or end of string)
func cutTimerValue(s, key string) (string, bool) {
	i := strings.Index(s, key)
	if i < 0 {
		return "", false
	}
	rest := s[i+len(key):]
	end := len(rest)
	for j := 0; j < len(rest); j++ {
		if rest[j] == ';' || rest[j] == '}' {
			end = j
			break
		}
	}
	return strings.TrimSpace(rest[:end]), true
}

// parseSystemdTime systemctl show time value → unix seconds:
// "Sat 2026-09-19 17:10:29 UTC" strips the trailing timezone abbreviation then parses as this machine's
// local timezone (systemctl and the agent share one machine and TZ, wall clocks agree); "@1695..." = epoch microseconds;
// n/a/empty/parse failure map to 0
func parseSystemdTime(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "n/a" {
		return 0
	}
	if strings.HasPrefix(s, "@") {
		if us, err := strconv.ParseFloat(s[1:], 64); err == nil {
			return int64(us / 1e6)
		}
		return 0
	}
	// strip the trailing timezone abbreviation (2-5 letters only, e.g. UTC/CST/CEST)
	if i := strings.LastIndexByte(s, ' '); i > 0 {
		tz := s[i+1:]
		if len(tz) >= 2 && len(tz) <= 5 && isAlphaTZ(tz) {
			s = s[:i]
		}
	}
	t, err := time.ParseInLocation("Mon 2006-01-02 15:04:05", s, time.Local)
	if err != nil {
		return 0
	}
	return t.Unix()
}

func isAlphaTZ(s string) bool {
	for _, ch := range s {
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')) {
			return false
		}
	}
	return true
}
