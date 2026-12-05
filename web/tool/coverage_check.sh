#!/usr/bin/env bash
# Coverage closeout check: parse lcov after vitest --coverage;
# every uncovered line and branch must be registered in known_uncoverable.txt (with a reason), or the check fails.
# Usage: web/tool/coverage_check.sh [--skip-test] (skip running tests when an lcov already exists)
set -euo pipefail
export LC_ALL=C  # comm depends on byte order; sort's default locale ordering differs from it
cd "$(dirname "$0")/.."

if [[ "${1:-}" != "--skip-test" ]]; then
  pnpm vitest run --coverage.enabled=true --coverage.reporter=lcov --coverage.include='src/**/*.{ts,tsx}'
fi

LCOV=coverage/lcov.info
KNOWN=tool/known_uncoverable.txt
[[ -f "$LCOV" ]] || { echo "缺少 $LCOV（先跑 vitest --coverage）" >&2; exit 1; }
[[ -f "$KNOWN" ]] || { echo "缺少 $KNOWN" >&2; exit 1; }

# lcov freshness: coverage conclusions must be based on this round's source. Reusing a leftover lcov from the
# previous round (without re-running vitest --coverage) counts the old coverage as current -- same as the Go side's
# 2026-10-11 false green (a stale local coverage.out validating a new repo, COV_RC=0 pushed green then CI went red).
# Only files covered by this lcov are compared (files absent from SF do not count as stale).
stale_src=$(comm -12 \
  <(find src -type f \( -name '*.ts' -o -name '*.tsx' \) -newer "$LCOV" -printf '%p\n' 2>/dev/null | sort -u) \
  <(awk -F: '/^SF:/ { print $2 }' "$LCOV" | sort -u))
if [[ -n "$stale_src" ]]; then
  echo "失败：lcov 早于以下源文件的改动，覆盖结论不可信（沿用上轮残留 lcov）" >&2
  printf '%s\n' "$stale_src" | sed 's/^/  /' >&2
  echo "修复：重跑 pnpm vitest run --coverage.enabled=true --coverage.reporter=lcov --coverage.include='src/**/*.{ts,tsx}' 后再校验" >&2
  exit 1
fi

# Uncovered lines (DA:0) and uncovered branches (BRDA taken is 0 or '-') -> "path:line" list
missed=$(awk -F'[,:]' '
  /^SF:/ { file=$2 }
  /^DA:/ { if ($3 == 0) print file ":" $2 }
  /^BRDA:/ { if ($5 == 0 || $5 == "-") print file ":" $2 }
' "$LCOV" | sed 's#^src/##' | sort -u)

registered=$(grep -v '^\s*#' "$KNOWN" | grep -v '^\s*$' \
  | awk '{print $1}' | sed 's#^src/##' | sort -u)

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
brf=$(awk -F: '/^BRF:/ { s += $2 } END { print s + 0 }' "$LCOV")
brh=$(awk -F: '/^BRH:/ { s += $2 } END { print s + 0 }' "$LCOV")
printf '行覆盖：%d/%d（%.2f%%），分支覆盖：%d/%d（%.2f%%）\n' \
  "$lh" "$lf" "$(awk "BEGIN { printf \"%.2f\", 100 * $lh / $lf }")" \
  "$brh" "$brf" "$(awk "BEGIN { if ($brf == 0) print 100; else printf \"%.2f\", 100 * $brh / $brf }")"
printf '未覆盖行/分支点：%d，已登记：%d\n' "$total_missed" "$total_known"

if [[ -n "$stale" ]]; then
  echo '提示：以下登记行实际已覆盖，可从登记表移除：'
  printf '%s\n' "$stale" | sed 's/^/  /'
fi

if [[ -n "$unregistered" ]]; then
  echo '失败：存在未登记的未覆盖行/分支：' >&2
  printf '%s\n' "$unregistered" | sed 's/^/  /' >&2
  exit 1
fi

echo '通过：全部未覆盖行/分支均已登记 KNOWN_UNCOVERABLE（有效覆盖 100%）'
