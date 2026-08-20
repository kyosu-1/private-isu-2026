#!/usr/bin/env bash
# 計測ループの本体。1回叩けば「ログ初期化 → ベンチ → 解析 → 記録」まで終わる。
#
# 出力は measurements/<timestamp>/ に全部入る:
#   score.json     ベンチの生の出力
#   alp.txt        エンドポイント別の集計（SUM降順 = 合計時間の重い順）
#   slow.txt       クエリ別の集計（pt-query-digest）
#   vmstat.txt     ベンチ中のCPU/IO
#   top.txt        ベンチ直後のプロセス別CPU
#   meta.txt       コミット・ホスト・条件
#
# usage: ./tools/bench/run.sh ["メモ"]
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

NOTE="${1:-}"
APP="${APP:-private-isu-1}"
BENCH_HOST="${BENCH:?BENCH が未設定です。make 経由で実行するか BENCH=<host> を渡してください}"
REMOTE_ROOT=/home/isucon/private_isu

TS="$(date +%Y%m%d-%H%M%S)"
OUT="measurements/$TS"
mkdir -p "$OUT"

TARGET_IP="${TARGET_IP:-$(ssh "$APP" 'hostname -I | awk "{print \$1}"')}"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo '-')"
SUBJECT="$(git log -1 --format=%s 2>/dev/null || echo '-')"

{
  echo "timestamp : $TS"
  echo "commit    : $COMMIT  $SUBJECT"
  echo "app       : $APP ($TARGET_IP)"
  echo "bench     : $BENCH_HOST"
  echo "note      : $NOTE"
  echo "dirty     : $(git status --porcelain | wc -l | tr -d ' ') files uncommitted"
} > "$OUT/meta.txt"

echo "==> [1/4] ログ初期化 ($APP)"
ssh "$APP" "set -euo pipefail
  sudo truncate -s 0 /var/log/nginx/access.log
  sudo truncate -s 0 /var/log/nginx/error.log
  sudo truncate -s 0 /var/log/mysql/slow.log 2>/dev/null || true
  # ベンチ中のリソースを裏で記録（ベンチは60秒 + initialize分の余裕）
  nohup sudo sh -c 'vmstat 1 90 > /tmp/vmstat.txt 2>&1' >/dev/null 2>&1 &
  # プロセス別CPU。「アプリを速くしたのにスコアが動かない」ときは、
  # そもそもアプリがマシン全体のCPUの何割を使っているかを見ないと判断できない
  # (nginx/mysqld が食っているなら、アプリの最適化はどれだけやっても効かない)。
  nohup sudo sh -c 'pidstat -u 1 80 > /tmp/pidstat.txt 2>&1' >/dev/null 2>&1 &
  sleep 0.2
"

# ベンチマーカー側も測る。
# アプリ側のCPUに余裕があるのにスコアが伸びないときは、
# 負荷をかける側が頭打ちになっている可能性を先に潰す必要がある。
ssh "$BENCH_HOST" "nohup sudo sh -c 'vmstat 1 90 > /tmp/vmstat.txt 2>&1' >/dev/null 2>&1 &
  sleep 0.2" >/dev/null 2>&1 || true

# ミドルウェアを再起動した直後は、アプリのコネクションプールに死んだ接続が残る。
# ベンチの最初のリクエストは GET /initialize なので、そこで掴むと
# 「初期化リクエストに失敗しました」で pass:false になり1回分無駄になる。
# 計測に入る前に一度叩いて、死んだ接続を追い出しつつ疎通を確認する。
echo "==> [1.5/4] ウォームアップ"
for path in / /initialize; do
  code="$(ssh "$APP" "curl -s -o /dev/null -w '%{http_code}' http://localhost$path")"
  echo "    GET $path -> $code"
  if [ "$code" != "200" ]; then
    echo "!! ウォームアップに失敗しました。ベンチを中止します。" >&2
    exit 1
  fi
done

echo "==> [2/4] ベンチ実行 -> http://$TARGET_IP"
set +e
ssh "$BENCH_HOST" "sudo -u isucon $REMOTE_ROOT/benchmarker/bin/benchmarker \
  -u $REMOTE_ROOT/benchmarker/userdata -t http://$TARGET_IP" \
  > "$OUT/score.json" 2> "$OUT/bench.stderr"
BENCH_RC=$?
set -e
cat "$OUT/score.json"

echo "==> [3/4] 解析"
ssh "$APP" "sudo top -bn1 -o %CPU | head -25" > "$OUT/top.txt" 2>&1 || true
ssh "$APP" "cat /tmp/pidstat.txt" > "$OUT/pidstat-raw.txt" 2>&1 || true
./tools/analyze/cpu-by-process.sh "$OUT/pidstat-raw.txt" > "$OUT/cpu-by-process.txt" 2>/dev/null || true
ssh "$APP" "cat /tmp/vmstat.txt" > "$OUT/vmstat.txt" 2>&1 || true
ssh "$BENCH_HOST" "cat /tmp/vmstat.txt" > "$OUT/vmstat-bench.txt" 2>&1 || true
# ネットワーク転送量。画像配信が支配的なので帯域が上限になっていないかを見る。
ssh "$APP" "cat /proc/net/dev | awk 'NR>2 {print \$1, \$2, \$10}'" > "$OUT/netdev.txt" 2>&1 || true
./tools/analyze/alp.sh  "$APP" > "$OUT/alp.txt"  2>&1 || true
./tools/analyze/slow.sh "$APP" > "$OUT/slow.txt" 2>&1 || true

echo "==> [4/4] 記録"
SCORE="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["score"])' "$OUT/score.json" 2>/dev/null || echo '')"
PASS="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["pass"])' "$OUT/score.json" 2>/dev/null || echo '')"
FAIL="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["fail"])' "$OUT/score.json" 2>/dev/null || echo '')"

if [ -z "$SCORE" ]; then
  echo "!! スコアを取得できませんでした（ベンチ失敗の可能性）: rc=$BENCH_RC" >&2
  echo "   $OUT/score.json / $OUT/bench.stderr を確認してください" >&2
  SCORE=0
fi

./tools/bench/record.sh "$SCORE" "$OUT" "$NOTE" "$PASS" "$FAIL"

echo
echo "==> measurements: $OUT"
echo "--- alp (上位) ---"; head -15 "$OUT/alp.txt" || true
