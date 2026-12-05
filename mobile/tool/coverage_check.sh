#!/usr/bin/env bash
# Coverage closeout check: parse lcov after flutter test --coverage;
# every uncovered line must be registered in known_uncoverable.txt (with a reason), or the check fails.
# Usage: mobile/tool/coverage_check.sh [--skip-test] (skip running tests when an lcov already exists)
set -euo pipefail
cd "$(dirname "$0")/.."

FLUTTER="${FLUTTER:-$HOME/development/flutter-3.47.5/bin/flutter}"

if [[ "${1:-}" != "--skip-test" ]]; then
  "$FLUTTER" test --coverage
fi

LCOV=coverage/lcov.info
KNOWN=tool/known_uncoverable.txt
[[ -f "$LCOV" ]] || { echo "缺少 $LCOV（先跑 flutter test --coverage）" >&2; exit 1; }
[[ -f "$KNOWN" ]] || { echo "缺少 $KNOWN" >&2; exit 1; }

# lcov freshness: coverage conclusions must be based on this round's source. Reusing a leftover lcov from the
# previous round (without re-running flutter test --coverage) counts the old coverage as current -- same as the Go side's 2026-10-11
# false green. Only files covered by this lcov are compared (files absent from SF do not count as stale).
stale_src=$(comm -12 \
  <(find lib -type f -name '*.dart' -newer "$LCOV" -printf '%p\n' 2>/dev/null | sort -u) \
  <(awk -F: '/^SF:/ { print $2 }' "$LCOV" | sort -u))
if [[ -n "$stale_src" ]]; then
  echo "失败：lcov 早于以下源文件的改动，覆盖结论不可信（沿用上轮残留 lcov）" >&2
  printf '%s\n' "$stale_src" | sed 's/^/  /' >&2
  echo "修复：重跑 flutter test --coverage 后再校验" >&2
  exit 1
fi

# Uncovered lines -> "path:line" list; paths normalized to be relative to lib/
missed=$(awk -F'[,:]' '
  /^SF:/ { file=$2 }
  /^DA:/ { if ($3 == 0) print file ":" $2 }
' "$LCOV" | sed 's#^lib/##' | sort -u)

registered=$(grep -v '^\s*#' "$KNOWN" | grep -v '^\s*$' \
  | awk '{print $1}' | sed 's#^lib/##' | sort -u)

total_missed=$(printf '%s\n' "$missed" | sed '/^$/d' | wc -l)
total_known=$(printf '%s\n' "$registered" | sed '/^$/d' | wc -l)

# Missed but unregistered = missed - registered
unregistered=$(comm -23 <(printf '%s\n' "$missed" | sed '/^$/d') \
  <(printf '%s\n' "$registered" | sed '/^$/d'))

# Registered but actually covered = registered - missed (registry is stale, nudge to clean up)
stale=$(comm -13 <(printf '%s\n' "$missed" | sed '/^$/d') \
  <(printf '%s\n' "$registered" | sed '/^$/d'))

lf=$(awk -F: '/^LF:/ { s += $2 } END { print s + 0 }' "$LCOV")
lh=$(awk -F: '/^LH:/ { s += $2 } END { print s + 0 }' "$LCOV")
printf '行覆盖：%d/%d（%.2f%%），未覆盖 %d 行，已登记 %d 行\n' \
  "$lh" "$lf" "$(awk "BEGIN { printf \"%.2f\", 100 * $lh / $lf }")" \
  "$total_missed" "$total_known"

if [[ -n "$stale" ]]; then
  echo '提示：以下登记行实际已覆盖，可从登记表移除：'
  printf '%s\n' "$stale" | sed 's/^/  /'
fi

if [[ -n "$unregistered" ]]; then
  echo '失败：存在未登记的未覆盖行：' >&2
  printf '%s\n' "$unregistered" | sed 's/^/  /' >&2
  exit 1
fi

echo '通过：全部未覆盖行均已登记 KNOWN_UNCOVERABLE（有效覆盖 100%）'
