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

## この環境で実際にやった順と、そのときのスコア（`scores/log.md` の実測）

| 時刻 | スコア | 変更 | 詳細 |
| --- | ---: | --- | --- |
| 21:57 | 4,140 | ベースライン（Go / 無改善） | |
| 22:15 | **36,013** | `comments` / `posts` にインデックス追加 | [indexes.md](improvements/indexes.md) |
| 22:20 | 38,061 | 一覧クエリを JOIN + LIMIT に（全件取得をやめる） | [n-plus-one.md](improvements/n-plus-one.md) |
| 22:22 | 39,072 | テンプレートを起動時に1回だけparse | [templates.md](improvements/templates.md) |
| 22:29 | **50,489** | 画像をファイル化して nginx 直配信 | [static-files.md](improvements/static-files.md) |
| 22:33 | **75,586** | `makePosts` の N+1 を IN句でまとめる | [n-plus-one.md](improvements/n-plus-one.md) |
| 22:35 | 84,487 | `digest()` の fork/exec を廃止 | [templates.md](improvements/templates.md) |
| 22:38 | **169,403** | 一覧クエリを `STRAIGHT_JOIN` で駆動表固定 | [n-plus-one.md](improvements/n-plus-one.md) |
| 22:43 | 185,773 | MySQLチューニング | [middleware-tuning.md](../decisions/middleware-tuning.md) |
| 22:45 | 193,350 | nginxチューニング | [middleware-tuning.md](../decisions/middleware-tuning.md) |
| 22:52 | 195,249 | `/initialize` の重い処理を非同期に | [static-files.md](improvements/static-files.md) |
| 22:54 | 204,414 | `SELECT *` をやめてBLOBを読まない | [static-files.md](improvements/static-files.md) |
| 22:57 | 212,264 | `interpolateParams` + コネクションプール | [templates.md](improvements/templates.md) |
| 22:59 | 218,768 | 新規投稿の画像をDBに保存しない | [static-files.md](improvements/static-files.md) |
| | | **← ここでベンチマーカーを `c7a.xlarge` に変更（アプリは無変更）** | |
| 23:24 | 286,936 | 同一コードで測り直し。差の67,416点は計測器の性能 | |
| 23:31 | 318,452 | `users` のインメモリキャッシュ | |
| 23:37 | 332,972 | 投稿のINSERTと画像ファイル作成をトランザクションで囲む | [static-files.md](improvements/static-files.md) |
| 23:49 | 340,404 | `GOGC=400` | |
| 23:53 | **758,615** | **画像に `Cache-Control` / `expires`** | [cache-headers.md](improvements/cache-headers.md) |
| 23:59 | 767,638 | ユーザーキャッシュに `account_name` 索引 | |
| 00:03 | 803,871 | テンプレートのreflect呼び出しを事前計算に | [templates.md](improvements/templates.md) |
| 00:29 | **873,466** | 計測ログOFF + 再起動後 | |

### 割合で並べ替えないこと

**同じ大きさの改善でも、そのときのスコアが低いほど割合は大きく出る。**
インデックス追加の「+714%」は適用時点が4,423点だったからで、絶対値では +31,590点。
同じ手を後半に入れても同じ割合にはならない。**割合は順位付けの根拠にならない。**

その上で、この環境で**桁が動いた**のは次の4つだった。

- インデックス追加（4,140 → 36,013）
- 画像をファイル化して nginx 直配信（38,061 → 50,489）
- N+1 の解消と実行計画の固定（50,489 → 169,403）
- **画像にキャッシュヘッダ（340,404 → 758,615）**

いずれも「1リクエストを速くする」ではなく **「やらなくていい仕事をやめる」** 系の変更。
細かいチューニングはその後でよい。

**ベースライン 4,140 → 873,466 で 211倍。**
ただし 23:24 で計測環境が変わっているので、そこをまたいだ比較はできない。

## 事故から学んだこと（同じ罠を踏まないため）

| 事故 | 何が起きたか | 教訓 |
| --- | --- | --- |
| **スコア0（`pass:false`）** | MySQL再起動後、Goのプールに死んだ接続が残り、最初の `GET /initialize` がそれを掴んだ | **ミドルウェアを再起動したらアプリも再起動し、ベンチ前にウォームアップする** |
| **fail=1（POST失敗）** | 一時ファイル名が `<path>.tmp<pid>` で一意でなく、並行保存が `ENOENT` で衝突。302を返せずベンチが落ちた | **一時ファイル名は `os.CreateTemp` でOSに一意性を保証させる** |
| **ディスク85%** | `/initialize` が投稿を消しても画像ファイルが残り続けた | **ファイル化したら「消す側」も実装する。`df -h /` を毎回見る** |
| **binlog 110MB/ベンチ** | `binlog_format=ROW` で1MB級BLOBが行イメージとして記録されていた | **書き込みの重さは slow.txt に出ない。`df` と `bo`（vmstat）で見る** |
