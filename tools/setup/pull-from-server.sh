#!/usr/bin/env bash
# サーバー上の「正」をローカルgitに取り込む。
#
# 初回のベースライン取得と、サーバー側で緊急に直したものを取り戻すときに使う。
# 平常時はローカルが正で、配布は tools/deploy/deploy.sh の向き（ローカル -> サーバー）。
#
# usage: ./tools/setup/pull-from-server.sh [ssh_host]   default: private-isu-1
set -euo pipefail

HOST="${1:-private-isu-1}"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
REMOTE_APP=/home/isucon/private_isu/webapp

cd "$ROOT"

echo "==> webapp (golang / public / sql / etc) from $HOST"
mkdir -p webapp
# Goの実装だけ取り込む。php/python/node/ruby は使わないので落とさない（合計200MB超）。
rsync -az --delete \
  --exclude='app' --exclude='.git' \
  "$HOST:$REMOTE_APP/golang/"  webapp/golang/
rsync -az --delete "$HOST:$REMOTE_APP/public/" webapp/public/
rsync -az --delete "$HOST:$REMOTE_APP/sql/"    webapp/sql/
rsync -az --delete "$HOST:$REMOTE_APP/etc/"    webapp/etc/

echo "==> /etc configs from $HOST"
# 競技で触るのは nginx と mysql。sudo 経由で読む。
for host_dir in etc/isu1; do
  mkdir -p "$host_dir"
  rsync -az --delete --rsync-path="sudo rsync" \
    --exclude='debian.cnf' \
    "$HOST:/etc/nginx/"  "$host_dir/nginx/"
  rsync -az --delete --rsync-path="sudo rsync" \
    --exclude='debian.cnf' \
    "$HOST:/etc/mysql/"  "$host_dir/mysql/"
  mkdir -p "$host_dir/systemd"
  rsync -az --rsync-path="sudo rsync" \
    "$HOST:/etc/systemd/system/isu-go.service" "$host_dir/systemd/"
done

echo "==> done"
git -C "$ROOT" status --short | head -40
