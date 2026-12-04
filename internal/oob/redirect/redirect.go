// Package redirect spec and validation of the fallback forwarding orchestration (OpenWrt bootstrap node slice C,
// docs/design/oob-openwrt-bootstrap.md §3).
//
// This package is pure logic only: rule spec validation, rule naming, expiry determination, ubus argument assembly.
// The real ubus calls live in internal/openwrt (client) and internal/agent/rpc (RPC surface).
//
// Three hard disciplines:
//  1. Rule names carry the cockpit prefix — rules this package creates and tears down are recognizable, so cleanup will not delete
//     user-authored rules, and users cannot easily delete this package's rules (naming is ownership).
//  2. Rules must carry a TTL — fallback forwarding is a temporary bridge and must not silently stay resident; TTL expiry and manual removal
//     are the only two exit paths.
//  3. The expiry instant is encoded into the rule name — fw4 rule objects have no expiry field and process memory is wiped on restart,
//     and only the name carrying the expiry instant achieves "an agent restart does not lose the expiry ledger".
//
// The ubus write contract (fw4's firewall.add_redirect/del_redirect) is not yet verified against real hardware,
// so argument assembly is isolated into pure functions: if the contract diverges, only this file and the client layer need to change,
// and callers stay untouched.
package redirect

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// RulePrefix the prefix for rule names created by this package (ownership marker).
const RulePrefix = "cockpit_"

// DefaultTTL default TTL: fallback forwarding expires after half an hour by default.
const DefaultTTL = 30 * time.Minute

// MaxTTL TTL ceiling: one day. Exceeding it is treated as a configuration error rather than a "resident rule".
const MaxTTL = 24 * time.Hour

// Spec the spec of a single fallback forwarding rule.
type Spec struct {
	// Label a human-readable label for the rule (used in the rule name and display); empty means derived from proto/target.
	// Only lowercase letters, digits, -, _ are allowed.
	Label string
	// Proto forwarding protocol: tcp or udp (icmp has no port semantics, not on this surface).
	Proto string
	// SrcZone / DstZone firewall zones: fw4 forwarding must fall between zones; with no evidence, do not guess.
	SrcZone string
	DstZone string
	// SrcIP source address restriction (empty = unrestricted); DstIP forwarding target address (required).
	SrcIP string
	DstIP string
	// SrcPort source port restriction (0 = unrestricted); DstPort forwarding target port (required, 1..65535).
	SrcPort int
	DstPort int
	// TTL how long the rule survives; <=0 uses DefaultTTL.
	TTL time.Duration
}

var labelRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,40}$`)

// ttl the effective TTL (clamped to the default and ceiling).
func (s Spec) ttl() time.Duration {
	t := s.TTL
	if t <= 0 {
		t = DefaultTTL
	}
	if t > MaxTTL {
		t = MaxTTL
	}
	return t
}

// EffectiveTTL the effective TTL (clamped to the default and ceiling).
func (s Spec) EffectiveTTL() time.Duration { return s.ttl() }

// Validate validates the spec: any single unmet condition is rejected, and the returned error text is user-facing.
func (s Spec) Validate() error {
	// An empty label is legal: RuleName derives it from proto/target, avoiding a hardcoded readable name per rule
	if s.Label != "" && !labelRe.MatchString(s.Label) {
		return fmt.Errorf("invalid label %q: want lowercase letters, digits, dot, dash or underscore, up to 41 chars", s.Label)
	}
	switch s.Proto {
	case "tcp", "udp":
	default:
		return fmt.Errorf("invalid proto %q: want tcp or udp", s.Proto)
	}
	if strings.TrimSpace(s.SrcZone) == "" {
		return fmt.Errorf("src zone is required")
	}
	if strings.TrimSpace(s.DstZone) == "" {
		return fmt.Errorf("dst zone is required")
	}
	if net.ParseIP(s.DstIP) == nil {
		return fmt.Errorf("invalid dst ip %q: want an IP address", s.DstIP)
	}
	if s.SrcIP != "" && net.ParseIP(s.SrcIP) == nil {
		return fmt.Errorf("invalid src ip %q: want an IP address", s.SrcIP)
	}
	if s.DstPort < 1 || s.DstPort > 65535 {
		return fmt.Errorf("invalid dst port %d: want 1..65535", s.DstPort)
	}
	if s.SrcPort < 0 || s.SrcPort > 65535 {
		return fmt.Errorf("invalid src port %d: want 0..65535", s.SrcPort)
	}
	if s.TTL < 0 {
		return fmt.Errorf("ttl %v must not be negative", s.TTL)
	}
	return nil
}

// RuleName the full rule name: prefix + label + expiry instant (unix seconds).
// Rule-name determinism is uniquely determined by "spec + applied time", so re-issuing the same spec can be recognized idempotently.
func RuleName(s Spec, appliedAt time.Time) string {
	label := strings.TrimSpace(s.Label)
	if label == "" {
		label = s.Proto + "." + s.DstIP + "." + strconv.Itoa(s.DstPort)
	}
	return RulePrefix + label + "_" + strconv.FormatInt(appliedAt.Add(s.ttl()).Unix(), 10)
}

// SplitRuleName parses a rule name back into the label and the expiry instant. Rule names not from this package always give ok=false.
func SplitRuleName(name string) (label string, expiry time.Time, ok bool) {
	if !Owned(name) {
		return "", time.Time{}, false
	}
	base := strings.TrimPrefix(name, RulePrefix)
	at := strings.LastIndex(base, "_")
	if at <= 0 {
		return "", time.Time{}, false
	}
	unix, err := strconv.ParseInt(base[at+1:], 10, 64)
	if err != nil {
		return "", time.Time{}, false
	}
	return base[:at], time.Unix(unix, 0), true
}

// Owned decides whether the rule name was created by this package (naming is ownership).
func Owned(name string) bool {
	return strings.HasPrefix(name, RulePrefix)
}

// IsExpired decides whether an already-parsed rule name has expired.
func IsExpired(name string, now time.Time) bool {
	_, expiry, ok := SplitRuleName(name)
	if !ok {
		return false
	}
	return !now.Before(expiry)
}

// ApplyPayload assembles the fw4 firewall.add_redirect arguments (pure assembly, no request sent).
// Field names match the fw4 rule object; a port of 0 means unrestricted and does not appear in the arguments.
func ApplyPayload(s Spec, name string) map[string]interface{} {
	payload := map[string]interface{}{
		"name":      name,
		"proto":     s.Proto,
		"src":       s.SrcZone,
		"dest":      s.DstZone,
		"dest_ip":   s.DstIP,
		"dest_port": strconv.Itoa(s.DstPort),
	}
	if s.SrcIP != "" {
		payload["src_ip"] = s.SrcIP
	}
	if s.SrcPort > 0 {
		payload["src_port"] = strconv.Itoa(s.SrcPort)
	}
	return payload
}

// RemovePayload assembles the fw4 firewall.del_redirect arguments.
func RemovePayload(name string) map[string]interface{} {
	return map[string]interface{}{"name": name}
}
