#!/usr/bin/env bash
# レスポンスHTMLが変更前後で1バイトも変わっていないことを確認する。
#
# レギュレーションで「レスポンス(HTML)のDOM構造」の変更は**失格**。
# テンプレートやレンダリング周りに手を入れるときは、
# 速くなったかどうかの前に「出力が同じか」を先に確かめる。
#
# GET /initialize の直後は初期データだけの決定的な状態になるので、
# そのタイミングで取れば変更前後を単純比較できる。
#
#   ./tools/analyze/html-diff.sh save     # 変更前に実行してスナップショットを取る
#   ... 変更して make deploy ...
#   ./tools/analyze/html-diff.sh check    # 変更後に実行して差分を見る
#
# usage: ./tools/analyze/html-diff.sh {save|check} [host]
set -euo pipefail

MODE="${1:-}"
HOST="${2:-${APP:-private-isu-1}}"
DIR=/tmp/html-snapshot

# 代表的なテンプレートを全部通す経路を選んである。
# index.html / posts.html / post.html / post_id.html / user.html / login.html
PATHS=(
  "/"
  "/posts/9999"
  "/posts?max_created_at=2016-01-02T11:46:21%2B09:00"
  "/@mary"
  "/login"
)

case "$MODE" in
  save|check) ;;
  *) echo "usage: html-diff.sh {save|check} [host]" >&2; exit 1 ;;
esac

# 取得のたびに初期化して、投稿数が増えていない状態に揃える
ssh "$HOST" "curl -s -o /dev/null http://localhost/initialize; sleep 1"

prefix="$( [ "$MODE" = save ] && echo before || echo after )"
ssh "$HOST" "mkdir -p $DIR"
for i in "${!PATHS[@]}"; do
  ssh "$HOST" "curl -s 'http://localhost${PATHS[$i]}' > $DIR/$prefix-$i.html"
done

if [ "$MODE" = save ]; then
  ssh "$HOST" "wc -c $DIR/before-*.html | tail -1"
  echo "==> スナップショットを取得した。変更して make deploy したあと check を実行する。"
  exit 0
fi

echo "==> 差分"
failed=0
for i in "${!PATHS[@]}"; do
  printf '  %-50s ' "${PATHS[$i]}"
  if ssh "$HOST" "diff -q $DIR/before-$i.html $DIR/after-$i.html >/dev/null 2>&1"; then
    echo "完全一致"
  else
    echo "差分あり"
    ssh "$HOST" "diff $DIR/before-$i.html $DIR/after-$i.html | head -10" || true
    failed=1
  fi
done

if [ "$failed" = 1 ]; then
  echo "!! HTMLが変わっている。DOM構造が変わっていれば失格なので、内容を確認すること。" >&2
  exit 1
fi
echo "==> すべて完全一致"
