#!/usr/bin/env bash
# webapp/sql/migrations/*.sql を番号順にすべて適用する。
#
# SQLをssh越しに文字列で渡すとバッククォートがシェルに食われるので、
# ファイルを転送して `mysql < file` で流す。
#
# 冪等: --force で流し、「既にあるインデックス/列」(Duplicate key|column name) は
# 成功扱いにする。それ以外のERRORが1つでもあれば失敗させる。
# 何度流してもよいし、環境を作り直したあとは必ず一度流すこと。
#
# スキーマ変更はレギュレーションで明示的に許可されている
# （「DBスキーマの変更やインデックスの作成・削除」）。
# InnoDBに永続化されるので再起動にも耐える。
#
# usage: ./tools/deploy/migrate.sh [host]
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

HOST="${1:-private-isu-1}"
DB=isuconp

for f in webapp/sql/migrations/*.sql; do
  [ -e "$f" ] || continue
  base="$(basename "$f")"
  echo "==> $base"

  remote="/tmp/migrate-$base"
  scp -q "$f" "$HOST:$remote"

  out="$(ssh "$HOST" "mysql --force -uisuconp -pisuconp $DB < '$remote' 2>&1" || true)"

  # パスワード警告は無視。Duplicate 系は「適用済み」として成功扱い。
  problems="$(printf '%s\n' "$out" \
    | grep -i '^ERROR' \
    | grep -vi 'Duplicate key name' \
    | grep -vi 'Duplicate column name' || true)"

  if [ -n "$problems" ]; then
    echo "$problems" >&2
    echo "    FAILED: $base" >&2
    exit 1
  fi

  if printf '%s' "$out" | grep -qi 'Duplicate key name'; then
    echo "    ok (一部は適用済みのためスキップ)"
  else
    echo "    ok"
  fi
done

echo "==> インデックス確認"
ssh "$HOST" "mysql -uisuconp -pisuconp $DB -N -e \"
  SELECT CONCAT(TABLE_NAME, '.', INDEX_NAME, ' (', GROUP_CONCAT(COLUMN_NAME ORDER BY SEQ_IN_INDEX), ')')
  FROM information_schema.STATISTICS
  WHERE TABLE_SCHEMA='$DB'
  GROUP BY TABLE_NAME, INDEX_NAME ORDER BY TABLE_NAME, INDEX_NAME;\" 2>/dev/null"
