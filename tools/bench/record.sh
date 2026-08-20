#!/usr/bin/env bash
# スコアを scores/log.md に追記し、前回比を出す。
#
# usage: ./tools/bench/record.sh <score> <measurement_dir> [note] [pass] [fail]
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

SCORE="${1:?usage: record.sh <score> <measurement_dir> [note] [pass] [fail]}"
DIR="${2:-}"
NOTE="${3:-}"
PASS="${4:-}"
FAIL="${5:-}"

LOG=scores/log.md
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo '-')"
SUBJECT="$(git log -1 --format=%s 2>/dev/null || echo '-')"
NOW="$(date '+%m-%d %H:%M')"

# 直前のスコア（表の最終行）
PREV="$(grep -oE '^\| [0-9-]+ [0-9:]+ \| *[0-9]+' "$LOG" 2>/dev/null | tail -1 | awk '{print $NF}' || true)"

DELTA="-"
if [[ "$PREV" =~ ^[0-9]+$ ]] && [[ "$SCORE" =~ ^[0-9]+$ ]] && [ "$PREV" -gt 0 ]; then
  DELTA="$(awk -v a="$SCORE" -v b="$PREV" 'BEGIN{printf "%+.1f%%", (a-b)*100.0/b}')"
fi

VERDICT=""
if [ "$PASS" = "False" ] || [ "$PASS" = "false" ]; then
  VERDICT="**FAIL**"
elif [[ "$FAIL" =~ ^[0-9]+$ ]] && [ "$FAIL" -gt 0 ]; then
  VERDICT="fail=$FAIL"
fi

printf '| %s | %s | %s | %s | `%s` | %s | %s |\n' \
  "$NOW" "$SCORE" "$DELTA" "${SUBJECT//|/\\|}" "$COMMIT" "${DIR#measurements/}" "$VERDICT $NOTE" >> "$LOG"

echo "recorded: score=$SCORE (prev=${PREV:-none}, $DELTA) -> $LOG"
