package rpc

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// cron next-run computation (see docs/guide/cron-design.md M2 D14-D16):
// the parse domains share the same source as validateCronExpr (cronFieldRe shape +
// cronFieldRanges ranges + cronAtExtensions whitelist), scanning minute by minute in the server local timezone.

// cronSchedule expanded per-field bit sets (bit0 corresponds to the field minimum: dom bit0=1 day, etc.)
type cronSchedule struct {
	min    uint64 // 60 bit
	hour   uint32 // 24 bit
	dom    uint32 // 31 bit (1..31 days)
	mon    uint16 // 12 bit (1..12 months)
	dow    uint8  // 7 bit (0..6, 0=Sunday; 7 already normalized)
	domAny bool
	dowAny bool
}

// cronAtSchedule @ shorthands → equivalent 5 fields (crontab(5) semantics); @reboot handled separately
var cronAtSchedule = map[string]string{
	"@hourly":   "0 * * * *",
	"@daily":    "0 0 * * *",
	"@weekly":   "0 0 * * 0",
	"@monthly":  "0 0 1 * *",
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
}

// nextCronRun computes the next trigger of expr after from (server local timezone),
// returning unix seconds; @reboot / parse failure / no trigger within 5 years return 0
func nextCronRun(expr string, from time.Time) int64 {
	s, err := parseCronSchedule(expr)
	if err != nil {
		return 0
	}
	// Start from the next whole minute (the currently passing minute does not count as "next")
	t := from.Truncate(time.Minute).Add(time.Minute)
	limit := from.AddDate(5, 0, 0)
	for t.Before(limit) {
		if s.matches(t) {
			return t.Unix()
		}
		t = t.Add(time.Minute)
	}
	return 0
}

// matches Vixie cron trigger decision: OR when both dom/dow are restricted, AND when either is *
func (s *cronSchedule) matches(t time.Time) bool {
	if s.mon&(1<<uint(t.Month())) == 0 {
		return false
	}
	domHit := s.dom&(1<<uint(t.Day())) != 0
	dowHit := s.dow&(1<<uint(t.Weekday())) != 0
	switch {
	case s.domAny && s.dowAny:
		// both sides unrestricted, always true
	case s.domAny:
		if !dowHit {
			return false
		}
	case s.dowAny:
		if !domHit {
			return false
		}
	default:
		if !domHit && !dowHit {
			return false
		}
	}
	return s.hour&(1<<uint(t.Hour())) != 0 &&
		s.min&(1<<uint(t.Minute())) != 0
}

// parseCronSchedule expression → bit sets; syntax domains match validateCronExpr
func parseCronSchedule(expr string) (*cronSchedule, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, fmt.Errorf("schedule is required")
	}
	if strings.HasPrefix(expr, "@") {
		if expr == "@reboot" {
			return nil, fmt.Errorf("@reboot has no next run")
		}
		if eq, ok := cronAtSchedule[expr]; ok {
			expr = eq
		} else {
			return nil, fmt.Errorf("unsupported @extension %q", expr)
		}
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, fmt.Errorf("schedule must have 5 fields")
	}
	s := &cronSchedule{}
	for i, f := range fields {
		lo, hi := cronFieldRanges[i][0], cronFieldRanges[i][1]
		for _, part := range strings.Split(f, ",") {
			m := cronFieldRe.FindStringSubmatch(part)
			if m == nil {
				return nil, fmt.Errorf("invalid schedule field %d: %q", i+1, part)
			}
			start, end := lo, hi
			if m[1] != "*" {
				n, err := strconv.Atoi(m[1])
				if err != nil || n < lo || n > hi {
					return nil, fmt.Errorf("invalid schedule field %d: %q", i+1, part)
				}
				start = n
				end = n
			}
			if m[2] != "" {
				n, err := strconv.Atoi(strings.TrimPrefix(m[2], "-"))
				if err != nil || n < lo || n > hi {
					return nil, fmt.Errorf("invalid schedule field %d: %q", i+1, part)
				}
				if m[1] == "*" {
					start = lo
				}
				end = n
				if start > end {
					return nil, fmt.Errorf("invalid range in field %d: %q", i+1, part)
				}
			}
			step := 1
			if m[3] != "" {
				n, err := strconv.Atoi(strings.TrimPrefix(m[3], "/"))
				if err != nil || n < 1 {
					return nil, fmt.Errorf("invalid step in field %d: %q", i+1, part)
				}
				step = n
			}
			for v := start; v <= end; v += step {
				switch i {
				case 0:
					s.min |= 1 << uint(v)
				case 1:
					s.hour |= 1 << uint(v)
				case 2:
					s.dom |= 1 << uint(v)
				case 3:
					s.mon |= 1 << uint(v)
				case 4:
					d := v
					if d == 7 {
						d = 0 // dow 7 is treated as 0 (Sunday); v is not modified to avoid disturbing step advancement
					}
					s.dow |= 1 << uint(d)
				}
			}
		}
	}
	s.domAny = fields[2] == "*"
	s.dowAny = fields[4] == "*"
	return s, nil
}
