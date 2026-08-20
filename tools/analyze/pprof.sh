#!/usr/bin/env bash
# 稼働中のGoアプリからCPUプロファイルを取る。
#
# 前提: app.go に net/http/pprof を仕込んで localhost:6060 で待ち受けていること。
# ベンチと**同時に**走らせないと意味のあるプロファイルにならないので、
# 別ターミナルで `make bench` を叩いてから、その最中にこれを実行する。
#
# usage: ./tools/analyze/pprof.sh [host] [seconds]
set -euo pipefail

HOST="${1:-private-isu-1}"
SEC="${2:-30}"
GO=/home/isucon/.local/go/bin/go

ssh "$HOST" "set -euo pipefail
  curl -fsS -o /tmp/cpu.pprof 'http://localhost:6060/debug/pprof/profile?seconds=$SEC' \
    || { echo 'pprofエンドポイントに繋がりません。app.go の pprof 有効化を確認してください。' >&2; exit 1; }
  $GO tool pprof -top -nodecount=30 /tmp/cpu.pprof 2>/dev/null
"
