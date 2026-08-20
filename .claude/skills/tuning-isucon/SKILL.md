---
name: tuning-isucon
description: Use when tuning a web application for a load-test score under time pressure - ISUCON, private-isu, benchmark scoring, "スコアを上げる", a benchmarker returning pass/score/fail JSON, or any single-server latency contest where changes must be measured one at a time.
---

# Tuning for a Benchmark Score

## 大原則

**計測なき改善は禁止。1改善 = 1コミット = 1ベンチ。**

ベンチは60秒＋前後処理で**約90秒**。7分もかからない。
「時間が無いからまとめて回す」は成り立たない — まとめた瞬間に、
下がったときどれが原因か分からなくなり、切り分けに何倍もかかる。

詳細な手順書は `docs/playbook/` にある。このスキルは**判断を間違えやすい点**だけを扱う。

## 実行順序

```
make bench                        # ログ初期化→ウォームアップ→ベンチ→解析→記録
  ↓  measurements/<ts>/ を読む
alp.txt の SUM 最上位、slow.txt の Profile 1位 を1つだけ選ぶ
  ↓
最小の変更を実装 → git commit（根拠を本文に書く）
  ↓
make deploy && make bench         # 上がれば継続、下がれば git revert
```

## 絶対に飛ばしてはいけない検証

### 1. SQLを変えたら EXPLAIN ANALYZE を見る

**「正しそうなクエリ」がそのまま最大のボトルネックになる。**

実測例: `posts JOIN users ON ... WHERE u.del_flg=0 ORDER BY p.created_at DESC LIMIT 20`
はオプティマイザが users を駆動表に選び、users 1222行 → posts 9961行を結合 →
全件ソートしていた（1回20.8ms、DB時間の70.6%）。
`STRAIGHT_JOIN` で駆動表を固定したら **0.098ms（213倍）**。

```sh
./tools/analyze/explain.sh "SELECT ..."
```

`Table scan on` / `Sort:` / actual rows が LIMIT より桁違いに大きい → 直っていない。

### 2. 負荷をかける側のCPUも測る

アプリ機に idle が出ているのにスコアが伸びないなら、**ベンチマーカーが先に飽和している**。
実測例: アプリ機 idle 37% / ベンチ機 idle 1〜3%。この状態でアプリを速くしてもスコアは動かない。

`measurements/<ts>/vmstat-bench.txt` を必ず見る。

### 3. fail > 0 は、スコアが上がっていても不採用

減点は 5xx が -10、リクエスト失敗が -20。「速いがたまに失敗する」は必ず負ける。

## レギュレーションの境界（越えると失格・無効）

| 判断 | 正解 | 間違い |
| --- | --- | --- |
| `innodb_flush_log_at_trx_commit` | **2**（プロセスkillでもOSがredoを持つ） | 0（プロセス再起動でデータを失う＝「再起動に耐える」を満たさない） |
| 画像・JS・CSS | 配信方法だけ変える | **内容を変える**（minify・再圧縮も含めて失格） |
| DOM | 変えない | 要素を削って軽くする（**失格**） |
| `GET /initialize` | 10秒以内。重い後始末は非同期に | 同期で全部やる（実測で4秒まで伸びた） |
| POST後のGET | 即座に反映 | 遅延書き込み・結果整合キャッシュ |
| サーバー台数 | private-isu は**1台のみ**。他インスタンスへの委譲は禁止 | DBを別サーバーに逃がす |

## 定石を疑う場面

| よくある定石 | この環境での実測 |
| --- | --- |
| 「buffer_pool は RAM の70〜80%」 | ワーキングセットは 114MB しかなかった。画像配信のページキャッシュに回す方が価値が高く **512MB が最適**。swap=0 なら取りすぎは OOM |
| 「静的ファイルに `expires` を付ける」 | ベンチが条件付きリクエストを使わないなら（alp の 3xx が 0）、**リクエスト数が減ってスコアが下がる**。付ける前に 3xx を見る |
| 「gzip_types を増やす」 | 転送量の99.8%が圧縮済み画像ならCPUの純損 |
| 「aio threads を入れる」 | wa が低くページキャッシュにヒットしているなら、cs が増えるだけ |

## ファイルを書くコードを足すときは

**一時ファイルに書いて rename する。一時ファイル名は `os.CreateTemp` で一意にする。**

`fmt.Sprintf("%s.tmp%d", path, os.Getpid())` は**呼び出しごとに一意にならない**。
同じIDへの並行保存で衝突し、負けた側が ENOENT で失敗する。
実測で POST がレスポンスを返せず `fail=1` になった。

書いたファイルが増え続けるなら、**消す側も同時に実装する**。
実測でディスクが15GBの85%まで埋まり、あと数回で競技続行不能だった。毎ベンチ `df -h /` を見る。

## サーバーの状態を変えたら

- **ミドルウェアを再起動したらアプリも再起動し、ベンチ前にウォームアップする。**
  死んだプール接続を最初の `GET /initialize` が掴んで `pass:false`（スコア0）になる。実測で1サイクル失った。
- **スキーマ変更は必ずファイルに残す**（`webapp/sql/migrations/*.sql`）。
  ssh で `ALTER TABLE` を直接叩くと、環境を作り直したとき再現できない。
- **サーバー上で直接編集しない。** ローカルの git が正で、反映は `make deploy` だけ。

## ベンチマーカーはブラックボックスとして扱う

**ソースを読んで挙動を先回りしない。** レギュレーション違反ではなくても競技として筋が悪い。
判断材料は外から観測できるものだけにする — スコア、fail、messages、
alp のステータス分布、自分のサーバーのログ。

「このヘッダを付けたら304を返して軽くなるか？」のような疑問は、
実装を読んで答えを出すのではなく、**入れて1回測る**。90秒で済む。

## Red Flags — 手を止めて計測に戻る

- 「N+1が見えているから計測は飛ばす」→ 次の一手が見えなくなる
- 「時間が無いから複数まとめてベンチする」→ ベンチは90秒。まとめる理由がない
- 「このクエリは明らかに速いはず」→ EXPLAIN ANALYZE を見ていないなら分かっていない
- 「定石だからこの値」→ このマシンの実測値から導いていないなら根拠がない
- 「スコアは下がったが理論的には速いはず」→ revert する
- 「fail は1件だけだから許容」→ POST失敗は大幅減点。原因を特定するまで進まない
- 「ベンチが頭打ちだからアプリをもっと速くする」→ 先にベンチ機のCPUを見る

## 締め（残り1時間）

1. `make restart-test` — 再起動に耐えるか（レギュレーション要件）
2. `make measure-off` — `long_query_time=0` のまま最終計測しない
3. 新規の大きい変更をしない
