# playbook — 本番中に開くドキュメント

競技中は考える時間がない。**上から順に読んで、そのまま実行する**ためのものだけを置く。

| 開くタイミング | ファイル |
| --- | --- |
| 開始直後（0〜30分） | [initial-setup.md](initial-setup.md) |
| 改善ループ中、毎回 | [measurement.md](measurement.md) |
| ボトルネックが決まったあと | [improvements/](improvements/README.md) |
| 残り1時間 | [endgame.md](endgame.md) |

## 1画面サマリ（迷ったらここだけ）

```
make bench            # 計測（ログ初期化→ウォームアップ→ベンチ→alp/slow/vmstat収集→scores/log.md追記）
                      # -> measurements/<ts>/ を読む
                      # -> alp.txt の SUM 最上位 + slow.txt の Profile 1位 を1つだけ潰す
git commit            # 1改善1コミット
make deploy && make bench   # 上がれば継続、下がれば git revert
```

**判断の閾値（この環境の実測ノイズ幅に基づく）**

- 同一コードの再計測で **4140 → 4423（+6.8%）** 振れた（`scores/log.md` 1〜2行目）。
- 性能に無関係な変更（pprof有効化）で **39072 → 38090（-2.5%）** 振れた。
- よって **±7%以内の差は「効いた」と言えない**。倍・桁が変わる改善から先に取る。
- **`fail > 0` はスコアが上がっていても不採用。** 減点は 5xx で -10、リクエスト失敗で -20。

## この環境で実際に効いた順（`scores/log.md` の実測）

| # | 改善 | スコア | DELTA | 詳細 |
| --- | --- | --- | ---: | --- |
| 0 | **キャッシュヘッダ（画像に expires）** | 340404 → **758615** | **+122.9%** | [improvements/cache-headers.md](improvements/cache-headers.md) |
| 1 | インデックス追加 | 4423 → **36013** | **+714%** | [improvements/indexes.md](improvements/indexes.md) |
| 2 | `STRAIGHT_JOIN` で駆動表を固定 | 84487 → **169403** | **+100.5%** | [improvements/n-plus-one.md](improvements/n-plus-one.md) |
| 3 | N+1 をIN句でまとめる | 50489 → **75586** | **+49.7%** | [improvements/n-plus-one.md](improvements/n-plus-one.md) |
| 4 | 画像をファイル化しnginx配信 | 38090 → **50489** | **+32.6%** | [improvements/static-files.md](improvements/static-files.md) |
| 5 | fork/exec のハッシュ計算をやめる | 75586 → **84487** | **+11.8%** | [improvements/templates.md](improvements/templates.md) |
| 6 | 一覧をJOIN+LIMITに（全件取得をやめる） | 36013 → **38061** | +5.7% | [improvements/n-plus-one.md](improvements/n-plus-one.md) |
| 7 | `SELECT *` をやめてBLOBを読まない | 195249 → **204414** | +4.7% | [improvements/static-files.md](improvements/static-files.md) |
| 8 | nginxチューニング | 185773 → **193350** | +4.1% ※fail=1 | [improvements/static-files.md](improvements/static-files.md) |
| 9 | `interpolateParams` + コネクションプール | 204414 → **212264** | +3.8% | [improvements/templates.md](improvements/templates.md) |
| 10 | `/initialize` の重い処理を非同期に | 189038 → **195249** | +3.3% | [improvements/static-files.md](improvements/static-files.md) |
| 11 | テンプレートの起動時parse | 38061 → **39072** | +2.7%（ノイズ幅内） | [improvements/templates.md](improvements/templates.md) |

**ベースライン 4140 → 212264 で x51.3。**
**うち #1〜#4 の4手だけで x40.9 を説明できる。大きい順にやる。**
**#7以降は全部 +5%未満＝ノイズ幅（±7%）の中。積み上げる価値はあるが、順番を間違えてはいけない。**

## 事故から学んだこと（同じ罠を踏まないため）

| 事故 | 何が起きたか | 教訓 |
| --- | --- | --- |
| **スコア0（`pass:false`）** | MySQL再起動後、Goのプールに死んだ接続が残り、最初の `GET /initialize` がそれを掴んだ | **ミドルウェアを再起動したらアプリも再起動し、ベンチ前にウォームアップする** |
| **fail=1（POST失敗）** | 一時ファイル名が `<path>.tmp<pid>` で一意でなく、並行保存が `ENOENT` で衝突。302を返せずベンチが落ちた | **一時ファイル名は `os.CreateTemp` でOSに一意性を保証させる** |
| **ディスク85%** | `/initialize` が投稿を消しても画像ファイルが残り続けた | **ファイル化したら「消す側」も実装する。`df -h /` を毎回見る** |
| **binlog 110MB/ベンチ** | `binlog_format=ROW` で1MB級BLOBが行イメージとして記録されていた | **書き込みの重さは slow.txt に出ない。`df` と `bo`（vmstat）で見る** |
