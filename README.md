# private-isu 2026

[private-isu](https://github.com/catatsuy/private-isu) を、レギュレーションを守った上で
どこまでスコアを伸ばせるか検証するリポジトリ。改善ループはClaude Codeが回す。

## 到達点

| | スコア | 倍率 |
| --- | ---: | ---: |
| ベースライン（Go / 無改善） | 4,140 | 1x |
| **最高記録** | **873,466** | **211x** |

- `fail = 0`（減点なし）
- **再起動試験に合格**（`sudo systemctl reboot` 後もサービスが自動起動し、画像ファイルも残る）
  - ただし合格を確認したのは `59e4b43`（873,466 を出したコミット）まで。
    そのあとの `52ac299`（memcachedの枯渇修正）は**再起動試験を通していない**。
    環境を作り直したら、まず `make restart-test` を通すこと
- 競技サーバーは一貫して **EC2 1台**（`c7a.large`）。レギュレーション遵守
- 計測 64回、コミット 50件。全ての改善に `measurements/` の実測根拠がある

改善の推移（詳細は [docs/playbook/improvements/](docs/playbook/improvements/)）:

| 時刻 | スコア | 変更 |
| --- | ---: | --- |
| 21:57 | 4,140 | ベースライン（Go / 無改善） |
| 22:15 | 36,013 | `comments` / `posts` にインデックス追加 |
| 22:20 | 38,061 | 一覧クエリを JOIN + LIMIT に（全件取得をやめる） |
| 22:22 | 39,072 | テンプレートを起動時に1回だけparse |
| 22:29 | 50,489 | 画像をファイル化して nginx 直配信 |
| 22:33 | 75,586 | `makePosts` の N+1 を IN句でまとめる |
| 22:35 | 84,487 | `digest()` の fork/exec を廃止 |
| 22:38 | 169,403 | 一覧クエリを `STRAIGHT_JOIN` で駆動表固定 |
| 22:43 | 185,773 | MySQLチューニング |
| 22:45 | 193,350 | nginxチューニング |
| 22:54 | 204,414 | `getPostsID` の `SELECT *` をやめてBLOBを読まない |
| 22:57 | 212,264 | `interpolateParams` + コネクションプール |
| 22:59 | 218,768 | 新規投稿の画像をDBに保存しない |
| | | **← ここでベンチマーカーを `c7a.xlarge` に変更（アプリは無変更）** |
| 23:24 | 286,936 | 同一コードで測り直し。差の67,416点は計測器の性能 |
| 23:31 | 318,452 | `users` のインメモリキャッシュ |
| 23:37 | 332,972 | 投稿のINSERTと画像ファイル作成をトランザクションで囲む |
| 23:49 | 340,404 | `GOGC=400` |
| 23:53 | **758,615** | **画像に `Cache-Control` / `expires`** |
| 23:59 | 767,638 | ユーザーキャッシュに `account_name` 索引 |
| 00:03 | 803,871 | テンプレートのreflect呼び出しを事前計算に |
| 00:29 | **873,466** | 計測ログOFF + 再起動後 |

**割合（対直前）で並べ替えていないのは、同じ大きさの改善でもその時点のスコアが
低いほど割合が大きく出てしまい、順位付けの根拠にならないため。**
たとえばインデックス追加は +714% だが、これは適用時点のスコアが4,423だったからで、
絶対値で見れば +31,590点。同じ手を後半に入れても同じ割合にはならない。

**効かなかったこと**も同じ価値がある → [negative-results.md](docs/playbook/improvements/negative-results.md)

> ⚠️ **08-20 23:24 を境にベンチマーカーのインスタンスタイプが変わっている**
> （`c7a.large` → `c7a.xlarge`。private-isu 公式の推奨構成）。
> 同一コードで 219,520 → 286,936 になっており、この境目をまたいだスコアは比較できない。
> 詳細は [scores/log.md](scores/log.md) の冒頭。

## 既知の問題（未解決）

**ベンチを連続で回すと2回目以降が壊れる。** 1回目 869,580 / fail=0 に対し、
直後の2回目は 483,262 / fail=7,383。失敗は接続レベル（`リクエストに失敗しました`）。

ディスク・EC2の帯域シェーピング・InnoDBのパージ遅延・アプリのリークはすべて否定済み。
残っている仮説は**ベンチマーカー側のエフェメラルポート枯渇**
（ベンチ終了数分後でも TIME_WAIT が 7,638 残る / 使えるポートは 28,231個）。
アプリではなく計測環境側の問題である可能性が高い。詳細は [docs/journal.md](docs/journal.md)。

**当面の計測プロトコル: ベンチの間隔を空け、`fail = 0` の回だけを採用する。**
`success` だけ見て `fail` を見落とさないこと（実際に一度見落とした）。

## 構成

| 使うEC2 | 役割 |
| --- | --- |
| `private-isu-1` (`c7a.large`) | 競技サーバー（nginx + Go + MySQL + memcached）。**レギュレーション上、使えるのはこの1台だけ** |
| `private-isu-2` (`c7a.xlarge`) | ベンチマーカー専用。競技サーバーではないのでレギュレーション対象外 |

## 再開する（環境は毎回作り直す）

EC2は使い終わったら落とす。作り直しは `make setup` 一発で、**約3分で完全復元できる**
（計測ツール導入 → Go切替 → コード配布 → マイグレーション → 画像1万件の書き出し → 計測ON）。

```sh
# 0. AWSセッション（切れていたら人間がブラウザでサインイン）
aws login --profile personal
aws sts get-caller-identity --profile personal

# 1. isuenv を最新に（--bench はこの作業で追加した v0.4.0 以降）
cd ~/ghq/github.com/kyosu-1/isuenv && go install . && isuenv version

# 2. 環境を作る（競技 c7a.large + ベンチ c7a.xlarge）
cd ~/ghq/github.com/kyosu-1/private-isu-2026
AWS_PROFILE=personal isuenv up private-isu --nodes 1 --bench --ttl 6h

# 3. ベンチ専用機から競技用サービスを止める（CPUを取られないため）
ssh private-isu-2 'sudo systemctl disable --now isu-ruby nginx mysql memcached'

# 4. ホスト情報を再生成（private IP は作り直すたびに変わる）
make hosts

# 5. 復元
make setup

# 6. MySQLの設定は再起動が必要（skip_log_bin / O_DIRECT / buffer_pool）
ssh private-isu-1 'sudo systemctl restart mysql'

# 7. 確認
make bench      # fail=0 で 85万点前後が出れば復元成功
```

グローバルIPが変わってSSHが通らなくなったら
`AWS_PROFILE=personal isuenv ssh private-isu` で貼り直す。

**終わったら必ず落とす。**

```sh
make down                          # インスタンスをterminate
AWS_PROFILE=personal isuenv list   # 残っていないことを確認
```

VPC・サブネット・SG・キーペアは無料なので残しておいてよい（次の `up` で再利用される）。
完全に消すなら `isuenv nuke`。TTLを付けているので、落とし忘れても自動でterminateされる。

## make ターゲット

```
make help           一覧
make info           いま何を対象にしているか

make setup          環境を作り直したあとの初期化を全部やる（冪等）
make hosts          private IP を hosts.generated.mk に再生成

make deploy         ローカル -> サーバー 配布 + ビルド + 再起動
make bench          ログ初期化 -> ウォームアップ -> ベンチ -> 解析 -> 記録（メインの入口）
make analyze        ベンチなしで直近ログを解析
make alp / slow / pprof / explain   個別の解析
make html-save / html-check         レスポンスHTMLが変わっていないか確認

make migrate        webapp/sql/migrations/*.sql を適用（冪等）
make dump-images    posts.imgdata を public/image/ に書き出す（冪等）

make measure-on     スロークエリ記録ON（改善中）
make measure-off    スロークエリ記録OFF（最終スコア狙いのベンチ前）
make restart-test   再起動試験（終了1時間前に必須）

make status         稼働中の環境とTTL
make down           環境を破棄
```

## 記録の在り処

| 知りたいこと | 見る場所 |
| --- | --- |
| 何をやったか（再現手順・ハマった点） | [docs/journal.md](docs/journal.md) |
| スコアの推移と判断 | [scores/log.md](scores/log.md) |
| 計測の生データ | `measurements/<timestamp>/` |
| 本番で開く手順書 | [docs/playbook/](docs/playbook/) |
| 効かなかったこと | [negative-results.md](docs/playbook/improvements/negative-results.md) |
| レギュレーション | [docs/reference/public_manual.md](docs/reference/public_manual.md) |
| AIエージェントの運用ルール | [CLAUDE.md](CLAUDE.md) |
| 計測改善ループのスキル | [.claude/skills/tuning-isucon/SKILL.md](.claude/skills/tuning-isucon/SKILL.md) |
| ミドルウェアチューニングの判断根拠 | [docs/decisions/middleware-tuning.md](docs/decisions/middleware-tuning.md) |

`measurements/<timestamp>/` の中身:

| ファイル | 内容 |
| --- | --- |
| `score.json` | ベンチの生出力（`pass` / `score` / `fail` / `messages`） |
| `alp.txt` | エンドポイント別集計（SUM降順） |
| `slow.txt` | クエリ別集計（pt-query-digest） |
| `vmstat.txt` / `vmstat-bench.txt` | アプリ機とベンチ機のCPU/IO |
| `cpu-by-process.txt` | **プロセス別CPU**（pidstat。`top -bn1` は %CPU が全部0.0%になるので使えない） |
| `netdev.txt` | 送受信バイト数 |
| `meta.txt` | コミット・対象ホスト・未コミット数 |

## gitで管理するもの / しないもの

**管理する**（＝これだけあれば同じ状態を作り直せる、という基準）

| パス | 理由 |
| --- | --- |
| `webapp/golang/` | アプリのソース。改善の主戦場 |
| `webapp/sql/migrations/` | スキーマ変更。ssh で直接 ALTER すると再現できなくなる |
| `webapp/public/` | 静的ファイル。**内容の変更はレギュレーション違反** |
| `etc/isu1/` | `/etc/nginx`, `/etc/mysql`, `/etc/memcached.conf`, systemd unit |
| `tools/` | 計測・デプロイの手順そのもの |
| `docs/` / `scores/` / `measurements/` | 判断の根拠 |

**管理しない**

| パス | 理由 |
| --- | --- |
| `webapp/golang/app` | ビルド成果物。サーバー側で `make deploy` のたびに作る |
| `webapp/public/image/` | DBから書き出した画像1.2GB。`make dump-images` で再生成できる |
| `hosts.generated.mk` | private IP。環境を作り直すたびに変わる |
| `php/` `python/` `node/` `ruby/` | 使わない参考実装。合計200MB超 |
