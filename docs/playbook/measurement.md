# 計測のプレイブック

**計測なき改善は禁止。** 変更前に「どの数字を見てそう決めたか」を1行で言えないなら、まだ手を動かすな。
理由: ISUCONで一番よくある負けパターンは「効かない改善に30分溶かす」こと。数字は当たりを引くためではなく、**外れを捨てるため**に取る。

---

## 0. 何を計測するか（4つだけ）

| 何を | ツール | 出力 | 答えること |
| --- | --- | --- | --- |
| エンドポイント別の時間配分 | alp（nginx LTSVログ） | `measurements/<ts>/alp.txt` | **どのURIを直すか** |
| クエリ別の時間配分 | pt-query-digest（MySQLスロークエリ） | `measurements/<ts>/slow.txt` | **どのクエリを直すか** |
| アプリ内部の時間配分 | pprof（Goのみ） | 都度取得 | **アプリのどの関数を直すか** |
| クエリの実行計画 | EXPLAIN / EXPLAIN ANALYZE | 都度取得 | **なぜそのクエリが遅いか** |
| マシンの飽和点 | vmstat / top | `measurements/<ts>/vmstat.txt` `top.txt` | **CPUかIOかメモリか** |
| ディスク残量 | `df -h /` | 都度確認 | **競技を続けられるか** |

この4つを1コマンドで全部取る。

```sh
make bench            # ログ初期化 → ウォームアップ → ベンチ → alp/slow/vmstat/top収集 → scores/log.md 追記
make bench "メモ"      # メモ付き（何を試したかを meta.txt に残す）
```

ベンチを回さずに直近のログだけ見たいとき:

```sh
make analyze          # alp + slow + プロセス別CPU をその場で表示
make alp              # alpだけ
make slow             # pt-query-digestだけ

./tools/analyze/explain.sh "SELECT ..."    # EXPLAIN と EXPLAIN ANALYZE をまとめて出す
```

### 読む順序（固定。迷わないためにこの順から動かさない）

1. `score.json` の `fail` を見る。**`fail > 0` なら性能の話は全部後回し**、まず落ちている原因を潰す。
2. `alp.txt` の SUM 最上位。ここが全体の時間の大半を持っている。
3. その URI が DB で詰まっているのか（`slow.txt`）、アプリで詰まっているのか（pprof）を切り分ける。
4. DBなら、**そのクエリの `EXPLAIN ANALYZE` を見る**。「インデックスがある」と「使われている」は別。
5. `vmstat.txt` で「そもそも何が飽和しているか」を確認して、上の判断と矛盾していないか見る。
6. `df -h /` を見る。**容量切れはどの計測にも出ないまま競技を終わらせる。**

---

## 1. alp の読み方

`tools/analyze/alp.sh` は `--sort sum -r` で出す。**SUM降順 = 潰す価値が高い順**。
パスパラメータは `-m` でまとめている（`/image/[0-9]+(\.(jpg|png|gif))?` など）。まとめないと1リクエスト1行になって集計にならない。

### どの列で何を判断するか

| 列 | 意味 | これで判断すること |
| --- | --- | --- |
| **SUM** | そのURIに費やした合計秒数 | **最優先。ここだけ見て対象を決める。** 60秒のベンチで SUM が大きいURI＝並列で詰まっているURI |
| **COUNT** | リクエスト数 | 「1回が重い」のか「回数で効いている」のかの切り分け。スコアの母数でもある |
| **AVG** | 1回あたり秒 | 実装が構造的に遅いかどうか |
| **P99** | 遅い方から1% | AVGと近ければ**全部一様に遅い**（構造の問題）。AVGから離れていれば**詰まり・ロック・GC**の問題 |
| **MAX** | 最悪値 | タイムアウト・失敗の予兆 |
| 2XX/3XX/4XX/5XX | ステータス内訳 | **4xx/5xxは減点。0でないなら最優先で潰す** |

### SUM と COUNT の組み合わせで手が決まる

実測（`measurements/20260820-221049/alp.txt`、スコア4423のとき）:

```
| COUNT | METHOD | URI                             |  AVG  |   SUM   |  P99  |
| 116   | GET    | /                               | 4.234 | 491.194 | 5.203 |
| 2324  | GET    | /image/[0-9]+(\.(jpg|png|gif))? | 0.008 |  18.395 | 0.096 |
```

- `GET /` : **COUNT 116 と少ないのに SUM が491秒**（60秒のベンチで491秒＝約8並列が常時ここで詰まっている）。AVG 4.234 と P99 5.203 が近い → 外れ値ではなく**全リクエストが一様に4秒かかる構造**。→ 実装かクエリを疑う。
- `/image/` : この時点では AVG 0.008 と安い。**しかし後で COUNT が 20645 に増えたら SUM 168秒で2位になった**（`20260820-221411/alp.txt`）。
  → **単価が安くても回数で効く。COUNT が伸びる余地があるURIは、速くなった後にもう一度見る。**

これがISUCONの本質で、**ボトルネックは潰すたびに移動する**。だから毎回 alp を取り直す。

### reqtime と apptime

nginx の LTSV には `reqtime`（nginxが受けてから返すまで）と `apptime`（upstreamの応答時間）を両方出している（`etc/isu1/nginx/nginx.conf`）。

- `reqtime` ≈ `apptime` → 遅いのはアプリ/DB。
- `reqtime` >> `apptime` → 遅いのは**nginx側**。静的ファイルの配信、バッファリング、`worker_connections`、keepalive を疑う。

生ログで直接見る:

```sh
ssh private-isu-1 "awk -F'\t' '{print \$7, \$8, \$4}' /var/log/nginx/access.log | sort -r | head -20"
```

---

## 2. pt-query-digest の読み方

`make slow` / `slow.txt`。冒頭の **Profile** が「合計実行時間の重いクエリ順」。ここも SUM思考。

```
# Overall: 72.73k total, 26 unique, 944.61 QPS, 8.29x concurrency
# Exec time           638s     1us   187ms     9ms    56ms    30ms    31us
# Rows sent          1.32M       0   9.77k   19.00
# Rows examine     676.54M       0  97.68k   9.52k

# Rank Query ID          Response time  Calls R/Call V/M   Item
#    1 0x624863D3...  419.1001 65.6%   3236 0.1295  0.01 SELECT comments
```
（`measurements/20260820-221049/slow.txt`）

### 各数字の意味と判断

| 数字 | 意味 | 判断 |
| --- | --- | --- |
| **Response time / %** | そのクエリの合計時間と全体比 | **30%を超えたら、そこだけ直せば全体が変わる**。上の例は1位で65.6% |
| **Calls** | 実行回数 | **alp の COUNT と割り算する**。`Calls ÷ そのURIのリクエスト数` が「1リクエストあたりのクエリ数」。2以上なら N+1 を疑う |
| **R/Call** | 1回あたり秒 | 大きい＝クエリ単体が重い（インデックス欠如・巨大な結果） |
| **Rows sent** | 返した行数 | アプリが実際に必要とした行数の上限 |
| **Rows examine** | **走査した行数** | **`examine ÷ sent` が本体**。下の表を見る |
| **V/M** | 実行時間のばらつき | 大きい＝条件次第で激変。ロック競合・キャッシュミスを疑う |
| **Query size** | クエリ文字列の長さ | MB級なら「BLOBのINSERT」か「巨大な `IN (...)`」。**Overall の max だけ見て決めつけず、Profile の該当クエリまで降りる** |
| **Lock time** | ロック待ち | 大きければ更新競合。private-isuでは基本ゼロ |

### Rows examine vs Rows sent —— これが最重要

**`Rows examine ÷ Rows sent` = 「1行返すために何行読んだか」＝インデックスの効き具合。**

| examine/sent | 意味 | 手 |
| ---: | --- | --- |
| 1〜2 | インデックスが効いている | 触らない |
| 10〜100 | 絞り込みが甘い | 複合インデックスの列順を見直す |
| **100以上** | **インデックスが無い（＝毎回フルスキャン）** | **インデックスを張る。最優先** |

実測（インデックス追加前）:

```
SELECT COUNT(*) AS count FROM comments WHERE post_id = ?
  Rows sent      1
  Rows examine   97.66k      -> 比 97,660 : 1
```

`comments` は全10万行。**1行返すために毎回10万行読んでいた**。これが「フルスキャンしている」ということ。
→ [improvements/indexes.md](improvements/indexes.md)

### Rows sent が大きいときは別の病気

```
SELECT id, user_id, body, mime, created_at FROM posts ORDER BY created_at DESC
  Rows sent    9.77k / call
  Rows examine 19.53k / call
```

examine/sent は約2でインデックスは効いている。**問題は 9.77k行も返していること**。
アプリは先頭20件しか使わない。→ **LIMIT と WHERE をSQLに移す**。
→ [improvements/n-plus-one.md](improvements/n-plus-one.md)

### Rows sent は少ないのに Rows examine が万単位 → **実行計画が悪い**

```
SELECT p.id, ... FROM posts p JOIN users u ON p.user_id = u.id
  WHERE u.del_flg = 0 ORDER BY p.created_at DESC LIMIT 20
    Rows sent     20
    Rows examine  10.67k        -> 比 533 : 1
```

**「`LIMIT 20` が付いているのに1万行読んでいる」＝ LIMITが効いていない。**
インデックスはある。使われていないだけ。**ここでEXPLAINに降りる。**

```sh
./tools/analyze/explain.sh "SELECT p.id, p.user_id, p.body, p.mime, p.created_at \
  FROM posts p JOIN users u ON p.user_id = u.id WHERE u.del_flg = 0 \
  ORDER BY p.created_at DESC LIMIT 20"
```

- **`EXPLAIN`** = MySQLが選んだ「計画」。`key`（使うインデックス）、`rows`（見積り行数）、`Extra` の `Using filesort` / `Using temporary` を見る。
- **`EXPLAIN ANALYZE`** = **実際に実行した結果**。`actual time=...` と `actual rows=...` が出る。**見積りではなく実測なのでこちらが正**。

このケースでは `users` が駆動表に選ばれており、
`users 全1222行 → posts 9961行を結合 → 全件ソート → LIMIT 20` で **20.8ms** かかっていた。
`STRAIGHT_JOIN` で `posts` を駆動表に固定したら **0.098ms（213倍）**。
→ [improvements/n-plus-one.md](improvements/n-plus-one.md) の B節

**規則: `Rows examine` が「LIMITの値」ではなく「テーブルの行数」に近いなら、必ず `EXPLAIN ANALYZE` を打つ。**

### Rows sent=1 / examine=1 なのに遅いときはBLOB

```
SELECT * FROM posts WHERE id = ?
  Calls        22118
  Exec time    32s  (avg 1ms)
  Rows sent    1
  Rows examine 1
```
（`measurements/20260820-221411/slow.txt`）

主キー1行取得なのに平均1ms。**`SELECT *` が `imgdata`（画像BLOB）まで引いているから**。
プラン最適でも転送量で死ぬ。→ 列を絞る／そもそもDBから出す。
→ [improvements/static-files.md](improvements/static-files.md)

### Calls が異常に多いとき（N+1の見つけ方）

alp の COUNT と突き合わせる。実測（`20260820-221411`）:

```
alp:  GET /image/... 20645 件, GET /posts/[0-9]+ 1473 件   -> 合計 22118
slow: SELECT * FROM posts WHERE id = ?  Calls = 22118
```

一致した → このクエリは「画像1枚につき1回」呼ばれている。**1リクエスト1クエリなのでN+1ではない**（この場合の手はBLOBを外すこと）。

逆に**一致しない**とき、たとえば `Calls 3236` に対して該当URIのリクエストが 256 件しかない → **1リクエストで12回以上引いている＝N+1**。

### 注意（この環境での実務上の罠）

- `slow.txt` には **画像INSERTの生バイナリが混ざる**。`grep` / `awk` が multibyte エラーで落ちるので、`grep -an` で行番号を出してから `sed -n 'A,Bp'` で切り出す。
- `alp.txt` / `slow.txt` の1行目に ssh の `Warning: Permanently added ...` が入る（スクリプトが `2>&1` で取っているため）。無視してよい。
- `long_query_time=0`（全クエリ記録）は**それ自体が重い**。最終スコアを狙うベンチの前に必ず `make measure-off`。

### 計測そのものが壊れる罠（実際に1サイクル溶かした）

**ミドルウェアを再起動した直後にベンチを回すと、`pass:false`（スコア0）になることがある。**

実例（`measurements/20260820-224116`）: MySQLの設定変更で `systemctl restart mysql` した後、
**Goアプリのコネクションプールに死んだ接続が残っていた**。
ベンチの最初のリクエストである `GET /initialize` がその接続を掴んで失敗し、
`{"pass":false,"score":0,"messages":["初期化リクエストに失敗しました"]}` になった。
**設定自体は正しかったのに、1サイクル（数分）を無駄にした。**

**対策（`tools/bench/run.sh` に組み込み済み）: ベンチの前にウォームアップして疎通を確認する。**

```sh
for path in / /initialize; do
  code="$(ssh "$APP" "curl -s -o /dev/null -w '%{http_code}' http://localhost$path")"
  [ "$code" = "200" ] || { echo "ウォームアップ失敗。ベンチを中止" >&2; exit 1; }
done
```

死んだ接続を追い出す効果と、**壊れた状態でベンチを回さない**効果の両方がある。

**規則: ミドルウェア（MySQL/nginx/memcached）を再起動したら、アプリも再起動してからベンチする。**

---

## 3. pprof の読み方（Go）

**alp と slow を見て「DBじゃない、アプリだ」と分かってから**取る。順番を逆にすると時間を溶かす。

前提: `app.go` に `net/http/pprof` が入っていて `localhost:6060` で待つ（この環境では commit `98f7515` で有効化済み）。
競技対象ポート(8080)と別にしてあるので、URIもレスポンスも変えない＝レギュレーションに触れない。

**ベンチと同時に取らないと意味がない。** 別ターミナルで:

```sh
make bench            # ターミナルA
make pprof            # ターミナルB（走行中に叩く。既定30秒のCPUプロファイル）
```

### flat / cum の見方

- **flat** = その関数自身が使ったCPU。**まずこれの上位10個**。
- **cum** = その関数から呼ばれた先も含む累計。呼び出し経路を辿るときに使う。

### 上位に出た名前 → 疑うこと

| 上位に出るもの | 意味 | 疑うこと・打つ手 |
| --- | --- | --- |
| `syscall.Syscall` / `runtime.read` / `runtime.write` / `internal/poll.*` | **syscallが支配的** | 1リクエストあたりのI/O回数が多い。①DBへの往復回数（N+1）②ファイルI/O ③ログ出力 ④コネクションを毎回張り直している（`SetMaxIdleConns` 未設定）⑤外部プロセス起動。**アプリのロジックを速くしても直らない。回数を減らす** |
| `runtime.mallocgc` / `runtime.gcBgMarkWorker` / `runtime.memmove` | **アロケーション過多でGCがCPUを食っている** | ①必要以上の行を取得している（全件取得→LIMIT）②`[]byte`の巨大コピー（BLOB）③テンプレートを毎回parse ④`fmt.Sprintf`/文字列結合の多用 ⑤sliceの`make`にcap未指定。**「作る量」を減らす。GCの設定をいじるのは最後** |
| `text/template.*` / `html/template.Parse` | 毎リクエストのテンプレートparse | 起動時に1回だけparseする → [improvements/templates.md](improvements/templates.md) |
| `regexp.MustCompile` / `regexp.*.doExecute` | 毎回の正規表現コンパイル | パッケージ変数に切り出す |
| `os/exec` / `syscall.forkAndExecInChild` | **外部コマンド起動** | private-isu ではパスワードハッシュが `/bin/bash -c "... openssl dgst -sha512"`。1ログインにつきプロセス2つ。Goのcrypto実装に置き換えると消える |
| `crypto/*` / `bcrypt` | ハッシュ計算そのもの | アルゴリズムは変えられないことが多い。**同じ入力の結果をキャッシュする**方向で考える |
| `encoding/json` | シリアライズ | 返す量を減らす |
| `database/sql.(*DB).conn` が cum で大きい | コネクション待ち | プール枯渇。`SetMaxOpenConns` / `SetMaxIdleConns` を設定する |

### この環境で pprof を見るべきタイミング

`vmstat` の `sy`（system CPU）が **30%前後**まで上がっている（インデックス投入後の全計測で `sy≈31%`）。
これは「アプリの計算」ではなく「syscall」でCPUを使っているということ。pprofを取れば `syscall` 系が上位に出るはず、という仮説の検証に使う。

---

## 4. vmstat / top — CPUバウンドかIOバウンドかメモリバウンドか

`make bench` はベンチ走行中の `vmstat 1 90` を `vmstat.txt` に残す。**これがマシンの真実**。

### 見る列

```
procs -----------memory---------- ---swap-- -----io---- -system-- -------cpu-------
 r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa st gu
```

| 列 | 意味 |
| --- | --- |
| `r` | 実行待ちプロセス数。**コア数を超え続けている＝CPU飽和** |
| `b` | I/O待ちでブロック中。**積み上がる＝IO飽和** |
| `si`/`so` | スワップイン/アウト。**非0＝メモリ不足。最悪** |
| `bi`/`bo` | ブロックI/O |
| `us` | ユーザーCPU（アプリ・MySQLの計算） |
| `sy` | システムCPU（syscall・カーネル） |
| `wa` | I/O待ち |
| `id` | アイドル |

### 切り分け手順（この順で1回だけ判定する）

```
1. si/so が非0 か？  -> YES: メモリバウンド。バッファプールを盛りすぎ or リークを疑う。ここで終了
2. wa が 20% 以上か？ -> YES: IOバウンド。ディスク。innodb_buffer_pool_size / fsync設定 / そもそも読む量
3. us + sy が 90% 以上か？
     us が支配的 -> CPUバウンド(計算)。フルスキャン・画像処理・ハッシュ・テンプレート
     sy が支配的 -> CPUバウンド(syscall)。往復回数・コネクション・ログ出力
4. どれでもなく id が余っている -> サーバーは暇。詰まっているのは別。
     -> 並列度が上がらない理由を探す(コネクションプール上限 / worker_connections / ロック / ベンチ側の飽和)
```

### 実測での使用例

`vmstat.txt` を平均するワンライナー（そのまま貼れる）:

```sh
grep -E '^[ 0-9]' measurements/<ts>/vmstat.txt | \
  awk 'NF>=17 && $1 ~ /^[0-9]+$/ {n++; us+=$13; sy+=$14; id+=$15; wa+=$16} \
       END {printf "us=%.1f sy=%.1f id=%.1f wa=%.1f\n", us/n, sy/n, id/n, wa/n}'
```

この環境で実際に出た値:

| 計測 | スコア | us | sy | id | wa | 読み |
| --- | ---: | ---: | ---: | ---: | ---: | --- |
| `221049` インデックス前 | 4423 | **90.8** | 2.3 | 6.7 | 0.4 | **完全なCPUバウンド(計算)**。`r` が10〜14に張り付き。MySQLがフルスキャンでCPUを焼いていた |
| `221411` インデックス後 | 36013 | 50.7 | **31.7** | 16.5 | 1.6 | usが半減、代わりに**syが31%**。ボトルネックが「計算」から「syscall（画像の往復）」へ移動 |
| `222724` 画像ファイル化後 | 50489 | 55.0 | 26.2 | 16.2 | 3.0 | syが下がった。`id` が16%残る＝**マシンはまだ余裕がある** |
| `223147` N+1解消後 | 75586 | **59.9** | 23.4 | 15.6 | 1.4 | usが再上昇。**残っているCPUの使い道が「重いJOIN」と「fork/exec」** |
| `223357` fork/exec廃止後 | 84487 | **63.3** | 20.0 | 15.8 | 1.4 | syがさらに下がった（プロセス起動が消えた） |
| `223635` STRAIGHT_JOIN後 | 169403 | **34.1** | 31.1 | 21.5 | **13.4** | **usが半減し `wa` が13%に。CPUバウンドからIOバウンドへ転換した** |
| `224430` nginxチューニング後 | 193350 | 33.5 | 28.7 | 22.9 | **15.2** | `wa` 15%。**次に効くのはディスクI/O側**（binlog・redo・ページキャッシュ） |

**読み方の実例:**

1. **`id` が余っているのにスコアが頭打ち（`222724`）→ マシンではなく構造が律速。**
   この段階で `innodb_buffer_pool_size` を触っても無駄。alp の SUM 上位（`GET /`）の中身を直すのが正しい。
   実際、次の2手（N+1解消・STRAIGHT_JOIN）で 50489 → 169403 になった。
2. **`us` が半減して `wa` が跳ねた（`223635`）→ ボトルネックが CPU から ディスク に移った。**
   ここで初めてミドルウェア（binlog・redoログ・バッファプール）を触る番が来る。
   **順序を逆にすると、CPUで詰まっている状態でディスク設定をいじることになり、何も変わらない。**

### top の罠（この環境で実際に踏んだ）

`measurements/<ts>/top.txt` は **`top -bn1` をベンチ終了後に撮っている**ので、
(1) 全プロセスが `0.0 %CPU` に見える（`-n1` は差分が取れず%CPUを計算できない）
(2) ベンチが終わった後の暇な状態が写っている
→ **プロセス別CPUの判断に使えない。**

飽和中のプロセス別CPUが見たいときは、ベンチを回している最中に別ターミナルで:

```sh
ssh private-isu-1 'top -bn2 -d1 -o %CPU | tail -25'      # 2回サンプルして2回目を読む
```

`mysqld` が支配 → DB側（インデックス/クエリ）。`app` が支配 → アプリ側（pprofへ）。`nginx` が支配 → 配信側。

---

## 5. 「この数字が出たらこれを疑う」対応表

**本番中はこの表だけ見ればいい。** 左の数字を観測したら、右をやる。

### score.json

| 観測 | 疑う | 打つ手 |
| --- | --- | --- |
| `"fail": N>0` | 機能が壊れた | **性能改善を全部止める。** 直前のコミットを revert して再現するか確認 |
| `"pass": false` + `score:0` | 失格条件、または**計測環境の事故** | DOM構造の変化／`/initialize` 10秒超／**ミドルウェア再起動後の死んだコネクション**。まずウォームアップして再計測し、それでも落ちるなら revert |
| スコアが前回比 ±7%以内 | **ノイズ** | 効果判定に使わない。同一コードで4140→4423(+6.8%)、無関係な変更で-2.5%の実績がある |

### alp.txt

| 観測 | 疑う | 打つ手 |
| --- | --- | --- |
| 1つのURIの SUM が全体の30%超 | そのエンドポイントの実装 | **そこだけ見る。他は無視** |
| COUNT小・SUM大（116件で491秒） | 1リクエストが構造的に重い | slow.txt / pprof へ |
| COUNT大・AVG小・SUM大（20645件×0.008s=168秒） | 回数で効いている | **アプリを通さない**（nginx直配信・キャッシュ・静的化） |
| AVG ≒ P99 | 全リクエストが一様に遅い | 実装の構造。特定条件ではない |
| P99 >> AVG（3倍以上） | 詰まり・ロック・GC・プール枯渇 | vmstat の `r`/`b`、コネクションプール |
| reqtime >> apptime | nginx側 | 静的配信、`worker_connections`、バッファ、keepalive |
| 4xx が出ている | 仕様変更ミス or 認証まわり | **減点。最優先で潰す**（`POST /` の422はCSRF、`/admin/banned` の403は正常系の場合あり。ベースラインと件数を比較して判断） |
| 5xx が出ている | アプリのエラー | `make logs` で journalctl を見る。**1件あたり-10点** |
| 静的ファイル（js/css/favicon）の SUM 合計が無視できない | アプリが静的配信している | nginx の `try_files` で直接返す |

### slow.txt

| 観測 | 疑う | 打つ手 |
| --- | --- | --- |
| **Rows examine ÷ Rows sent ≧ 100** | **インデックス欠如** | `WHERE`＋`ORDER BY` の列で複合インデックス → [indexes.md](improvements/indexes.md) |
| Rows examine ≒ テーブル全行数 | フルスキャン | 同上 |
| Rows sent が数千〜万/call | 全件取得してアプリで捨てている | `WHERE`/`LIMIT` をSQLに移す → [n-plus-one.md](improvements/n-plus-one.md) |
| Calls ÷ 該当URIのリクエスト数 ≧ 2 | **N+1** | IN句でまとめる / JOINする → [n-plus-one.md](improvements/n-plus-one.md) |
| **Rows sent が LIMIT の値なのに Rows examine が万単位** | **実行計画が悪い（駆動表の選択ミス）** | **`EXPLAIN ANALYZE` を打つ。`STRAIGHT_JOIN` で駆動表を固定** → [n-plus-one.md](improvements/n-plus-one.md) |
| Rows sent=1, examine=1 なのに R/Call が 1ms級 | **BLOB等の巨大カラムを `SELECT *` している** | 列を明示。画像はDBから出す → [static-files.md](improvements/static-files.md) |
| `EXPLAIN` の `Extra` に `Using filesort` / `Using temporary` | ソート・一時テーブルが発生 | `ORDER BY` の列をインデックスに含める／駆動表を固定 |
| **Profile 上位が INSERT に入れ替わった** | 読み取りは直り切った | 書き込み側へ（`binlog`、`innodb_flush_log_at_trx_commit`）。**ただし「再起動後にデータが残る」を壊さない範囲で** |
| Query size が MB級 | ①BLOBのINSERT（画像投稿）②巨大な `IN (...)` をアプリで組み立てている | **Profile の該当クエリまで降りて、どちらか判別する。** この環境の max 1.19MB は `INSERT posts`（画像）で、全Query sizeの72%。②なら `COUNT`/`JOIN` でSQL側に寄せる |
| `ADMIN PREPARE` が Calls 上位（実測: 206,478回 / 9.3秒 / 全体の4.5%） | prepared statement の作り直し | DSNに `interpolateParams=true`、クエリ本数そのものを減らす |
| 上位が INSERT | 書き込み側 | `innodb_flush_log_at_trx_commit`、バルク化。**ただし「再起動後にデータが残ること」を壊さない範囲で** |
| V/M が 0.1超 | ばらつき大 | ロック競合・バッファプールミス |

### vmstat.txt

| 観測 | 疑う | 打つ手 |
| --- | --- | --- |
| `si`/`so` が非0 | メモリ不足 | `innodb_buffer_pool_size` を減らす。プロセス内キャッシュを疑う |
| `wa` ≧ 20% | ディスクIOバウンド | バッファプール、`innodb_flush_*`、読む量そのもの |
| `us` ≧ 85%（実測90.8%） | CPUバウンド（計算） | フルスキャン・画像処理・ハッシュ・テンプレート |
| `sy` ≧ 25%（実測31.7%） | CPUバウンド（syscall） | 往復回数・コネクション・ログ出力 → pprofで確認 |
| `r` がコア数超で張り付き | 実行待ち行列が飽和 | 上のus/syの区別に従う |
| `b` が積み上がる | IO待ち行列 | ディスク |
| `id` が10%以上余る | **マシンは飽和していない** | 並列度が上がらない理由を探す（プール上限／`worker_connections`／ロック／**ベンチ側の飽和**） |
| `free` が減り `buff/cache` が増える | 正常（ページキャッシュ） | ただし画像をファイル化した後は `df -h /` でディスク残量も見る |
| `bo`（block out）が突発的に跳ねて `wa` が瞬間的に20%超 | チェックポイント集中・binlog の fsync | `innodb_redo_log_capacity`、`skip_log_bin`（**1台構成でレプリカが無い場合のみ**） |
| `wa` が回を追うごとに増える | データが増えてページキャッシュに乗り切らなくなった | `df -h /` と `free -h` を確認。不要ファイルを消す |

### top（ベンチ走行中に取ったもの）

| 観測 | 疑う |
| --- | --- |
| `mysqld` が支配 | DB。インデックス／クエリ |
| `app`（isu-go）が支配 | アプリ。pprofへ |
| `nginx` が支配 | 配信。gzip、静的ファイル |
| `openssl` / `bash` が並ぶ | 外部コマンド起動（private-isuのパスワードハッシュ） |
| 全部 0.0% | **`top -bn1` の仕様。取り直す**（`top -bn2 -d1`） |

---

## 6. 計測そのものを止めるのを忘れない

```sh
make measure-off      # スロークエリ(long_query_time=0)を止める
```

理由: 全クエリ記録は毎クエリでディスクに書く。**最終スコアを狙うベンチでは必ずOFF**。
nginxのLTSVログは十分軽いので常時ONでよい。

`measure.sh` は `SET GLOBAL` で切り替える（MySQL再起動不要）。恒久設定 `etc/isu1/mysql/conf.d/zz-isucon.cnf` は `slow_query_log=0` なので、**サーバーを再起動すれば自動的にOFFに戻る**。
