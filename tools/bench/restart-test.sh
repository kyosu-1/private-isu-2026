#!/usr/bin/env bash
# 再起動試験。
#
# レギュレーションに「各サーバの設定およびデータ構造は任意のタイミングでの
# サーバ再起動に耐えること」「ベンチマーク実行時に書き込まれたデータは
# 再起動後にも取得できること」とある。
# メモリ上のキャッシュや手で起動したプロセスに依存していると、ここで落ちる。
#
# 競技終了の1時間前には必ず一度通しておくこと。
#
# usage: ./tools/bench/restart-test.sh [host...]
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

HOSTS=("${@:-private-isu-1}")

for HOST in "${HOSTS[@]}"; do
  echo "==> $HOST : reboot"
  ssh "$HOST" 'sudo systemctl reboot' || true
done

echo "==> 起動待ち"
for HOST in "${HOSTS[@]}"; do
  for i in $(seq 1 60); do
    if ssh -o ConnectTimeout=5 -o BatchMode=yes "$HOST" 'systemctl is-system-running --wait >/dev/null 2>&1; true' 2>/dev/null; then
      echo "  $HOST up"
      break
    fi
    sleep 5
  done
done

echo "==> サービス確認"
for HOST in "${HOSTS[@]}"; do
  echo "--- $HOST"
  ssh "$HOST" "systemctl is-active isu-go nginx mysql || true
    curl -fsS -o /dev/null -w 'GET / -> %{http_code} (%{time_total}s)\n' http://localhost/ || echo 'GET / FAILED'"
done

echo "==> 再起動後のベンチで確認する"
./tools/bench/run.sh "再起動試験"
