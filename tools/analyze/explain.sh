#!/usr/bin/env bash
# 任意のSQLの実行計画を見る。
# ssh越しに文字列で渡すとバッククォートが食われるので、ファイルにして転送する。
#
# usage: ./tools/analyze/explain.sh "SELECT ..."  [host]
#        echo "SELECT ..." | ./tools/analyze/explain.sh - [host]
set -euo pipefail

SQL="${1:?usage: explain.sh <SQL|-> [host]}"
HOST="${2:-private-isu-1}"
[ "$SQL" = "-" ] && SQL="$(cat)"

tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT
{
  printf 'EXPLAIN %s;\n' "${SQL%;}"
  printf 'EXPLAIN ANALYZE %s;\n' "${SQL%;}"
} > "$tmp"

scp -q "$tmp" "$HOST:/tmp/explain.sql"
ssh "$HOST" "mysql -uisuconp -pisuconp isuconp -t < /tmp/explain.sql 2>/dev/null"
