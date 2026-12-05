#!/usr/bin/env bash
# Coverage gate check: parse coverage.out; uncovered statement blocks must be
# covered by an entry in tool/known_uncoverable.txt (per-block comparison or falling within a registered
# range), otherwise fail.
#
# Usage: tool/coverage_check.sh [coverage.out path]
#   defaults to ./coverage.out (the artifact produced by go test -coverprofile in CI and locally)
#
# Same criterion as the identically named scripts in web/tool/ and mobile: "effective coverage 100%" on
# all three platforms — anything uncovered must be registered with a reason. The difference is granularity:
# Go coverage is statement-block level (one coverprofile line = one block,
# startLine.startCol,endLine.endCol,numStmt,count); this script compares block line ranges against entries.
#
# Registration entry format (<path>:<start>,<end> <reason>):
#   - end >= start is treated as a "range": a block whose start line falls within the range counts as registered (used for
#     blanket exemptions, e.g. probe main() scenario orchestration)
#   - start == end is treated as a "single line": the block start line equals that line
set -euo pipefail
export LC_ALL=C  # comm depends on byte order
cd "$(dirname "$0")/.."

PROFILE="${1:-coverage.out}"
KNOWN=tool/known_uncoverable.txt
[[ -f "$PROFILE" ]] || { echo "缺少 $PROFILE（先跑 go test -coverprofile=$PROFILE ./...）" >&2; exit 1; }
[[ -f "$KNOWN" ]] || { echo "缺少 $KNOWN" >&2; exit 1; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Uncovered blocks → "path startLine endLine numStmt"; skip numStmt=0 pseudo-blocks
# (Go emits lines even for statement-less blocks, inflating the coverage denominator to 0 — a false report)
# The same block may appear on multiple lines in the profile (external test packages instrument the same
# source file separately with different counts) — aggregate per block taking the max count: any line >0
# counts as covered, otherwise you get a false "0 and >0 coexisting" uncovered report.
awk -v mod='github.com/cuihairu/cockpit/' '
  /^mode:/ { next }
  {
    if (index($0, mod) == 0) next
    loc = substr($0, index($0, mod) + length(mod))
    nstmt = $(NF-1); cnt = $NF
    if (nstmt + 0 == 0) next
    n = split(loc, a, ":")
    path = substr(loc, 1, length(loc) - length(a[n]) - 1)
    split(a[n], r, ",")
    split(r[1], s, "."); split(r[2], e, ".")
    key = path " " s[1] " " e[1]
    if (!(key in seen)) { seen[key] = 1; max[key] = cnt + 0; nst[key] = nstmt }
    else if (cnt + 0 > max[key]) { max[key] = cnt + 0 }
  }
  END {
    for (key in seen) if (max[key] == 0) print key " " nst[key]
  }
' "$PROFILE" | sort -u > "$tmp/missed"

# All files seen in the profile (including covered ones). Stale determination only covers files present in
# this profile, so a subset profile (e.g. -tags rdp dual package) cannot flag unrelated registrations as stale
awk -v mod='github.com/cuihairu/cockpit/' '
  /^mode:/ { next }
  index($0, mod) == 0 { next }
  {
    loc = substr($0, index($0, mod) + length(mod))
    n = split(loc, a, ":")
    print substr(loc, 1, length(loc) - length(a[n]) - 1)
  }
' "$PROFILE" | sort -u > "$tmp/profilepaths"

# Profile freshness: coverage verdicts must be based on this round's source. Reusing a leftover profile
# from the previous round (go test -coverprofile not rerun) counts last round's coverage as today's —
# on 2026-10-11 locally validating the repo after probe main() grew to 1013 lines with an 08:27
# stale profile, COV_RC=0 false green and the CI statement-level gate went red after push. Compare only
# files covered by this profile (files absent from a subset profile do not count as expired); .find is
# scoped to module directories, which naturally excludes .acceptance snapshots and node_modules .go files.
find cmd core internal scripts -name '*.go' -newer "$PROFILE" \
  -printf '%p\n' 2>/dev/null | sort -u > "$tmp/newer_go"
stale_src=$(comm -12 "$tmp/newer_go" "$tmp/profilepaths")
if [[ -n "$stale_src" ]]; then
  echo "失败：profile 早于以下源文件的改动，覆盖结论不可信（沿用上轮残留 profile）" >&2
  printf '%s\n' "$stale_src" | sed 's/^/  /' >&2
  echo "修复：重跑 go test -short ./... -coverprofile=$PROFILE -covermode=atomic 后再校验" >&2
  exit 1
fi

# Registration table → "path start end" (entries look like path:start,end)
grep -v '^[[:space:]]*#' "$KNOWN" | grep -v '^[[:space:]]*$' \
  | awk '{
      key = $1
      n = split(key, a, ":")
      rng = a[n]
      split(rng, r, ",")
      path = substr(key, 1, length(key) - length(a[n]) - 1)
      print path, r[1], r[2]
    }' | sort -u -k1,1 -k2,2n > "$tmp/registered"

missed_n=$(wc -l < "$tmp/missed")
known_n=$(wc -l < "$tmp/registered")

# Unregistered block: the block start line equals no registration start and falls in no registration range
unregistered=$(awk '
  NR == FNR { p[++nr] = $1; s[nr] = $2; e[nr] = $3; next }
  {
    hit = 0
    for (i = 1; i <= nr; i++) {
      if (p[i] != $1) continue
      if (s[i] == e[i]) { if ($2 == s[i]) { hit = 1; break } }
      else if ($2 >= s[i] && $2 <= e[i]) { hit = 1; break }
    }
    if (!hit) print $1 ":" $2 "," $3
  }
' "$tmp/registered" "$tmp/missed")

# Registered but no uncovered content in the block = stale (including drift)
# Judged per registration entry (key path:start line, not path): with multiple entries for one file, an
# uncovered block in a main() range must not misjudge the same file's closure entry as "covered"; and
# only judged when the file appears in this profile (files absent from a subset profile are not reported stale)
stale=$(awk '
  FILENAME == ARGV[1] { p[++nr] = $1; s[nr] = $2; e[nr] = $3; next }
  FILENAME == ARGV[2] { files[$1] = 1; next }
  {
    for (i = 1; i <= nr; i++) {
      if (p[i] != $1) continue
      if (s[i] == e[i]) { if ($2 == s[i]) { covered[$1 ":" s[i]] = 1; break } }
      else if ($2 >= s[i] && $2 <= e[i]) { covered[$1 ":" s[i]] = 1; break }
    }
  }
  END {
    for (i = 1; i <= nr; i++) {
      if ((p[i] in files) && !((p[i] ":" s[i]) in covered)) print p[i] ":" s[i] "," e[i]
    }
  }
' "$tmp/registered" "$tmp/profilepaths" "$tmp/missed")

# Total statements / covered statements: likewise aggregated per block (avoiding double counting
# across lines); any line >0 means the block is covered
total_stmts=$(awk -v mod='github.com/cuihairu/cockpit/' '
  /^mode:/ { next }
  index($0, mod) == 0 { next }
  {
    nstmt = $(NF-1)
    if (nstmt + 0 == 0) next
    loc = substr($0, index($0, mod) + length(mod))
    n = split(loc, a, ":")
    path = substr(loc, 1, length(loc) - length(a[n]) - 1)
    split(a[n], r, ",")
    split(r[1], s, ".")
    key = path " " s[1]
    if (!(key in seen)) { seen[key] = 1; nst[key] = nstmt }
    if ($NF + 0 > 0) covered[key] = 1
  }
  END {
    t = 0; c = 0
    for (key in nst) { t += nst[key]; if (key in covered) c += nst[key] }
    printf "%d %d", t, c
  }' "$PROFILE")
read -r total_stmts covered_stmts <<< "$total_stmts"
missed_stmts=$(awk '{s += $4} END {print s+0}' "$tmp/missed")

printf '语句覆盖：%d/%d（%.2f%%）\n' "$covered_stmts" "$total_stmts" \
  "$(awk "BEGIN { printf \"%.2f\", 100 * $covered_stmts / $total_stmts }")"
printf '未覆盖块：%d（%d 语句），登记项：%d\n' "$missed_n" "$missed_stmts" "$known_n"

if [[ -n "$stale" ]]; then
  echo '提示：以下登记路径已无对应未覆盖块（可能已覆盖或区间漂移），请复核：'
  printf '%s\n' "$stale" | sed 's/^/  /'
fi

if [[ -n "$unregistered" ]]; then
  echo '失败：存在未登记的未覆盖语句块：' >&2
  printf '%s\n' "$unregistered" | sed 's/^/  /' >&2
  exit 1
fi

echo '通过：全部未覆盖语句块均已登记 known_uncoverable（有效覆盖 100%）'