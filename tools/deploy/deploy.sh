#!/usr/bin/env bash
# ローカルの内容をサーバーへ配布し、ビルドして再起動する。
#
# 「サーバー上で直接編集しない」を守るための唯一の反映経路。
# アプリコードも /etc の設定も、ローカルのgitが正。
#
# usage: ./tools/deploy/deploy.sh [host...]
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

HOSTS=("${@:-private-isu-1}")
REMOTE_APP=/home/isucon/private_isu/webapp
GO=/home/isucon/.local/go/bin/go

# 未コミットの変更があるまま配布すると、あとで「どのコードのスコアか」が
# 分からなくなる。警告は出すが止めはしない（競技中に止まる方が損）。
if ! git diff --quiet || ! git diff --cached --quiet; then
  echo "warning: 未コミットの変更があります。ベンチ前に commit してください。" >&2
fi

for HOST in "${HOSTS[@]}"; do
  echo "==> $HOST : sync"
  # SSHユーザー(ubuntu)は isucon グループに入っていないので /home/isucon 配下に書けない。
  # rsync 側を sudo -u isucon で動かして、所有者を isucon のまま更新する。
  ISUCON_RSYNC='sudo -u isucon rsync'
  # アプリコード（ビルド成果物は送らない。サーバー側でビルドする）
  rsync -az --delete --exclude='app' --exclude='.git' \
    --rsync-path="$ISUCON_RSYNC" webapp/golang/ "$HOST:$REMOTE_APP/golang/"
  # public/image/ はDBから書き出した画像(1GB超)が入るサーバー側の実体なので、
  # --delete で消さないよう必ず除外する。
  rsync -az --delete --exclude='image/' \
    --rsync-path="$ISUCON_RSYNC" webapp/public/ "$HOST:$REMOTE_APP/public/"

  # /etc の設定。--delete は付けない（消し事故を避ける）
  hostdir="etc/${HOST##*-}"
  [ -d "etc/isu${HOST##*-}" ] && hostdir="etc/isu${HOST##*-}"
  if [ -d "$hostdir/nginx" ]; then
    rsync -az --rsync-path="sudo rsync" "$hostdir/nginx/" "$HOST:/etc/nginx/"
  fi
  if [ -d "$hostdir/mysql" ]; then
    rsync -az --rsync-path="sudo rsync" "$hostdir/mysql/" "$HOST:/etc/mysql/"
  fi
  if [ -d "$hostdir/memcached" ]; then
    rsync -az --rsync-path="sudo rsync" "$hostdir/memcached/" "$HOST:/etc/"
  fi
  if [ -d "$hostdir/systemd" ]; then
    rsync -az --rsync-path="sudo rsync" "$hostdir/systemd/" "$HOST:/etc/systemd/system/"
  fi

  echo "==> $HOST : build & restart"
  ssh "$HOST" "set -euo pipefail
    # ビルドも isucon ユーザーで行う（サービスの実行ユーザーと揃える）
    sudo -u isucon -H sh -c 'cd $REMOTE_APP/golang && $GO build -o app .'

    sudo nginx -t
    sudo systemctl daemon-reload
    sudo systemctl restart isu-go
    sudo systemctl reload nginx

    sleep 1
    systemctl is-active isu-go nginx mysql
    curl -fsS -o /dev/null -w 'GET / -> %{http_code} (%{time_total}s)\n' http://localhost/
  "
done

echo "==> deployed to: ${HOSTS[*]}"
