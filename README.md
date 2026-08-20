# private-isu 2026

[private-isu](https://github.com/catatsuy/private-isu) を、レギュレーションを守った上で
どこまでスコアを伸ばせるか検証するリポジトリ。改善ループはClaude Codeが回す。

運用ルールは [CLAUDE.md](./CLAUDE.md)、やったことの記録は [docs/journal.md](./docs/journal.md)、
スコアの推移は [scores/log.md](./scores/log.md)。

## 構成

| 使うEC2 | 役割 |
| --- | --- |
| `private-isu-1` | 競技サーバー（nginx + Go + MySQL + memcached）。**レギュレーション上、使えるのはこの1台だけ** |
| `private-isu-4` | ベンチマーカー専用。競技サーバーではないのでレギュレーション対象外 |

`private-isu-2` / `private-isu-3` は、単台の伸びしろを出し切ったあとの
「ISUCON本番想定の3台構成練習」（レギュレーション外）用に確保してある。

## はじめかた

```sh
# 1. 環境を作る（isuenv。AWSプロファイルは personal）
AWS_PROFILE=personal isuenv up private-isu --nodes 4 --ttl 8h

# 2. 計測ツール導入 + Go切り替え + 計測ON
make setup

# 3. ローカルの内容を配布
make deploy

# 4. 計測ループを回す
make bench
```

セッションが切れていたら `aws login --profile personal` を人間が実行する。
グローバルIPが変わってSSHが通らなくなったら `AWS_PROFILE=personal isuenv ssh private-isu` で貼り直す。

## make ターゲット

```
make help           一覧
make info           いま何を対象にしているか

make setup          環境を作り直したあとの初期化を全部やる（ツール導入/Go切替/配布/マイグレーション/画像書き出し/計測ON）
make hosts          private IP を hosts.generated.mk に再生成

make deploy         ローカル -> サーバー 配布 + ビルド + 再起動
make bench          ログ初期化 -> ベンチ -> 解析 -> 記録（メインの入口）
make analyze        ベンチなしで直近ログを解析
make alp / slow / pprof   個別の解析

make measure-on     スロークエリ記録ON（改善中）
make measure-off    スロークエリ記録OFF（最終スコア狙いのベンチ前）
make restart-test   再起動試験（終了1時間前に必須）

make status         稼働中の環境とTTL
make down           環境を破棄
```

## gitで管理するもの / しないもの

**管理する**（＝これだけあれば同じ状態を作り直せる、という基準）

| パス | 理由 |
| --- | --- |
| `webapp/golang/` | アプリのソース。改善の主戦場 |
| `webapp/public/` | 静的ファイル。**内容の変更はレギュレーション違反**なので、配信方法を変えるとき用の参照 |
| `webapp/sql/migrations/` | インデックス等のDB変更（`make migrate` が番号順に適用）。`webapp/sql/schema.sql` は初期スキーマの参照 |
| `etc/isu1/` | `/etc/nginx`, `/etc/mysql`, systemd unit。サーバーの設定もコードとして持つ |
| `tools/` | 計測・デプロイの手順そのもの |
| `docs/journal.md` | 実行したコマンドの記録。再現性の要 |
| `scores/log.md` | スコアの推移と判断 |
| `measurements/*/` | alp・スロークエリ・vmstatのサマリ。「なぜその改善をしたか」の根拠 |
| `docs/reference/` | 上流のマニュアル・レギュレーション（AMIには同梱されていない） |

**管理しない**

| パス | 理由 |
| --- | --- |
| `webapp/golang/app` | ビルド成果物。サーバー側で `make deploy` のたびに作る |
| `webapp/sql/dump.sql.bz2` 相当 | 1.2GB。AMIの `/home/isucon/backup/mysqldump.sql.bz2` にある |
| `hosts.generated.mk` | private IP。環境を作り直すたびに変わる |
| `measurements/**/raw/` | 生ログ。サマリだけ残す |
| `php/` `python/` `node/` `ruby/` | 使わない参考実装。合計200MB超 |

## ライセンス

MIT（[LICENSE](./LICENSE)）。
`webapp/` と `docs/reference/` は [catatsuy/private-isu](https://github.com/catatsuy/private-isu)
（MIT, Copyright (c) 2016 KANEKO Tatsuya）由来で、同ファイル内にその表示を同梱している。
