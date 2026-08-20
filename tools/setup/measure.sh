#!/usr/bin/env bash
# 計測ログのON/OFFを切り替える。
#
# MySQLのスロークエリは long_query_time=0（全クエリ記録）にすると重いので、
# 計測したいときだけ動的に入れる。SET GLOBAL なので **MySQLの再起動は不要**。
# 恒久設定( /etc/mysql/conf.d/zz-isucon.cnf )では slow_query_log=OFF にしてあり、
# 再起動したら勝手に切れる = レギュレーションの「再起動に耐える」を邪魔しない。
#
# nginx の LTSV ログは十分軽いので常時ONにしている（設定は etc/isu*/nginx にある）。
#
# usage: ./tools/setup/measure.sh {on|off} [host...]
set -euo pipefail

# 波括弧を ${1:?...} のメッセージに入れると閉じ括弧でパラメータ展開が切れるので、
# usage は自前で出す。
MODE="${1:-}"
shift || true
HOSTS=("${@:-private-isu-1}")

# 出力先も動的に固定する。既定は /var/lib/mysql/<hostname>-slow.log になり、
# ホスト名（=IP）が変わると解析スクリプトのパスが合わなくなるため。
SLOW_FILE=/var/log/mysql/slow.log

case "$MODE" in
  on)  SQL="SET GLOBAL slow_query_log = 0;
            SET GLOBAL slow_query_log_file = '$SLOW_FILE';
            SET GLOBAL long_query_time = 0;
            SET GLOBAL slow_query_log = 1;" ;;
  off) SQL="SET GLOBAL slow_query_log = 0;" ;;
  *)   echo "usage: measure.sh {on|off} [host...]" >&2; exit 1 ;;
esac

for HOST in "${HOSTS[@]}"; do
  echo "==> $HOST : measure $MODE"
  ssh "$HOST" "set -euo pipefail
    if systemctl is-active --quiet mysql; then
      sudo mysql -e \"$SQL\"
      sudo mysql -e \"SELECT @@slow_query_log AS slow_query_log,
                             @@long_query_time AS long_query_time,
                             @@slow_query_log_file AS file\\\\G\"
    else
      echo 'mysql is not running on this host — skip'
    fi
  "
done
