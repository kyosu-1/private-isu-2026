#!/usr/bin/env bash
# nginxアクセスログをalpで集計する。SUM（合計時間）降順 = 潰す価値が高い順。
#
# private-isu のパスパラメータを持つエンドポイントは -m でまとめないと
# /image/12345.jpg が全部ばらけて意味のある集計にならない。
#
# usage: ./tools/analyze/alp.sh [host]
set -euo pipefail

HOST="${1:-private-isu-1}"
LOG="${ACCESS_LOG:-/var/log/nginx/access.log}"

# private-isu のURI設計に合わせたグルーピング
MATCH='/image/[0-9]+(\.(jpg|png|gif))?,/posts/[0-9]+,/@[^/]+,/css/.+,/js/.+,/img/.+'

ssh "$HOST" "alp ltsv --file '$LOG' \
  --sort sum -r \
  -m '$MATCH' \
  -o count,method,uri,min,avg,max,sum,p99,2xx,3xx,4xx,5xx"
