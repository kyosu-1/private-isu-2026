#!/usr/bin/env bash
# 参考実装をGoに切り替える。AMIの初期状態はRuby。
# 冪等。既にGoならなにもしない。
#
# usage: ./tools/setup/use-go.sh [host...]
set -euo pipefail

HOSTS=("${@:-private-isu-1}")

for HOST in "${HOSTS[@]}"; do
  echo "==> $HOST"
  ssh "$HOST" "set -euo pipefail
    for svc in isu-ruby isu-node isu-python; do
      systemctl is-enabled \$svc >/dev/null 2>&1 && sudo systemctl disable --now \$svc || true
    done
    sudo systemctl enable --now isu-go
    sleep 2
    systemctl is-active isu-go
    curl -fsS -o /dev/null -w 'GET / -> %{http_code} (%{time_total}s)\n' http://localhost/
  "
done
