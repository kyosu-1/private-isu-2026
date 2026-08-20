#!/usr/bin/env bash
# 直近のログをその場で解析して表示する（ベンチは回さない）。
# ベンチ込みで記録まで残したいときは tools/bench/run.sh を使う。
#
# usage: ./tools/analyze/analyze.sh [host]
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"
HOST="${1:-private-isu-1}"

echo "################ alp (合計時間の重い順) ################"
./tools/analyze/alp.sh "$HOST" || true
echo
echo "################ slow query (上位10) ################"
./tools/analyze/slow.sh "$HOST" | head -120 || true
echo
echo "################ プロセス別CPU ################"
ssh "$HOST" 'sudo top -bn1 -o %CPU | head -20' || true
