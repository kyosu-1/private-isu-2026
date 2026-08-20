#!/usr/bin/env bash
# 再起動試験。
#
# レギュレーションに「各サーバの設定およびデータ構造は任意のタイミングでの
# サーバ再起動に耐えること」「ベンチマーク実行時に書き込まれたデータは
# 再起動後にも取得できること」とある。
# メモリ上のキャッシュや手で起動したプロセス、systemctl enable し忘れた
# サービスに依存していると、ここで落ちる。
#
# 競技終了の1時間前には必ず一度通しておくこと。
#
# usage: ./tools/bench/restart-test.sh [host...]
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

HOSTS=("${@:-private-isu-1}")
SSH_OPTS=(-o ConnectTimeout=5 -o BatchMode=yes -o StrictHostKeyChecking=no -o LogLevel=ERROR)

# 再起動前の boot id を控える。
# 「sshが繋がったこと」だけを起動完了の判定に使うと、まだ落ちていない
# 再起動前のsshdに繋がって誤判定する（実際にそれで誤検知した）。
declare -a BOOT_IDS
for i in "${!HOSTS[@]}"; do
  BOOT_IDS[$i]="$(ssh "${SSH_OPTS[@]}" "${HOSTS[$i]}" 'cat /proc/sys/kernel/random/boot_id')"
  echo "==> ${HOSTS[$i]} : boot_id(before) = ${BOOT_IDS[$i]}"
done

for HOST in "${HOSTS[@]}"; do
  echo "==> $HOST : reboot"
  # rebootはshutdownではないので instance-initiated-shutdown-behavior=terminate
  # には引っかからない（terminateされるのはhalt/poweroffのとき）。
  ssh "${SSH_OPTS[@]}" "$HOST" 'sudo systemctl reboot' || true
done

echo "==> 起動待ち（boot_id が変わるまで）"
for i in "${!HOSTS[@]}"; do
  HOST="${HOSTS[$i]}"
  for attempt in $(seq 1 90); do
    now="$(ssh "${SSH_OPTS[@]}" "$HOST" 'cat /proc/sys/kernel/random/boot_id' 2>/dev/null || true)"
    if [ -n "$now" ] && [ "$now" != "${BOOT_IDS[$i]}" ]; then
      echo "    $HOST rebooted (boot_id=$now)"
      break
    fi
    sleep 5
    [ "$attempt" = 90 ] && { echo "!! $HOST が再起動しませんでした" >&2; exit 1; }
  done
  # systemd の起動完了まで待つ（degraded でも起動は終わっている）
  ssh "${SSH_OPTS[@]}" "$HOST" 'systemctl is-system-running --wait >/dev/null 2>&1 || true'
done

echo "==> サービス確認"
FAILED=0
for HOST in "${HOSTS[@]}"; do
  echo "--- $HOST"
  ssh "${SSH_OPTS[@]}" "$HOST" "
    for svc in isu-go nginx mysql; do
      printf '%-10s %s\n' \"\$svc\" \"\$(systemctl is-active \$svc)\"
    done
    printf 'GET /            %s\n' \"\$(curl -s -o /dev/null -w '%{http_code}' http://localhost/)\"
    printf 'GET /image/1.jpg %s\n' \"\$(curl -s -o /dev/null -w '%{http_code}' http://localhost/image/1.jpg)\"
    printf 'images on disk   %s\n' \"\$(ls -1 /home/isucon/private_isu/webapp/public/image | wc -l)\"
  " || FAILED=1
done
[ "$FAILED" = 1 ] && { echo "!! 再起動後の確認に失敗しました" >&2; exit 1; }

echo
echo "==> 再起動後のベンチで最終確認"
# run.sh はベンチ機を環境変数 BENCH で受け取る。
# このスクリプトを make を介さず直接叩いたときのために、
# hosts.generated.mk から拾って渡す（無ければ run.sh 側でエラーになる）。
if [ -z "${BENCH:-}" ] && [ -f hosts.generated.mk ]; then
  BENCH="$(awk -F':= *' '/^BENCH/ {print $2}' hosts.generated.mk)"
  export BENCH
fi
./tools/bench/run.sh "再起動試験後"
