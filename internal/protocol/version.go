package protocol

import (
	"strconv"
	"strings"
)

// CompareVersion compares two capability version strings (semver-lite); the return value -1/0/1 means
// a<b / a==b / a>b respectively.
//
// Rules (P0 Agent contract first piece, see docs/design/agent-capability-contract.md §4.2,
// the "version has no contract semantics" gap):
//   - split by '.' and compare segment by segment; numeric segments compare as integers ("1.10" > "1.9");
//   - missing segments in the shorter string count as "0" ("1" == "1.0.0");
//   - an empty string counts as "0" (the lowest missing version);
//   - a leading 'v' prefix is ignored;
//   - a non-purely-numeric segment compares as string lexicographic order (semver-lite: no
//     pre-release precedence, and no build metadata parsing).
func CompareVersion(a, b string) int {
	a = strings.TrimSpace(strings.TrimPrefix(a, "v"))
	b = strings.TrimSpace(strings.TrimPrefix(b, "v"))
	if a == "" {
		a = "0"
	}
	if b == "" {
		b = "0"
	}
	as := strings.Split(a, ".")
	bs := strings.Split(b, ".")
	n := len(as)
	if len(bs) > n {
		n = len(bs)
	}
	for i := 0; i < n; i++ {
		av, bv := "0", "0"
		if i < len(as) {
			av = as[i]
		}
		if i < len(bs) {
			bv = bs[i]
		}
		if cmp := compareSegment(av, bv); cmp != 0 {
			return cmp
		}
	}
	return 0
}

// VersionSatisfies reports whether actual meets the minimum version requirement (actual >= min).
// An empty min means no version check (aligned with the caller semantics of CapabilitySatisfies).
func VersionSatisfies(actual, min string) bool {
	if min == "" {
		return true
	}
	return CompareVersion(actual, min) >= 0
}

// compareSegment compares a single version segment: when both sides are purely numeric
// it compares as integers, otherwise as string lexicographic order (keeping a stable total order, never returning an error).
func compareSegment(a, b string) int {
	an, aerr := strconv.Atoi(a)
	bn, berr := strconv.Atoi(b)
	if aerr == nil && berr == nil {
		switch {
		case an < bn:
			return -1
		case an > bn:
			return 1
		default:
			return 0
		}
	}
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}