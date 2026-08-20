#!/usr/bin/env bash
# posts.imgdata を public/image/ 配下にファイルとして書き出す。
# nginx が /image/ を直接返せるようにするための一括処理。冪等（既存ファイルは飛ばす）。
#
# 環境を作り直したあとに一度だけ実行する。
#
# usage: ./tools/deploy/dump-images.sh [host]
set -euo pipefail

HOST="${1:-private-isu-1}"
REMOTE_APP=/home/isucon/private_isu/webapp
GO=/home/isucon/.local/go/bin/go

ssh "$HOST" "set -euo pipefail
  sudo -u isucon -H sh -c '
    cd $REMOTE_APP/golang
    $GO build -o /tmp/dumpimages ./cmd/dumpimages
    set -a; . /home/isucon/env.sh; set +a
    IMAGE_DIR=$REMOTE_APP/public/image /tmp/dumpimages
  '
  echo -n 'image dir: '; sudo du -sh $REMOTE_APP/public/image
  echo -n 'files: '; ls -1 $REMOTE_APP/public/image | wc -l
  df -h / | tail -1
"
