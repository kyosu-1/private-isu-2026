# 作業ログ (private-isu 2026-08-20)

再現性のため、**実行したコマンドと結果をすべてここに時系列で記録する**。
「あとで同じ状態を作り直せること」が目的なので、失敗した試行も消さずに残す。

記録ルール:

- 1エントリ = 1アクション。`### HH:MM 何をしたか` の見出しで始める。
- コマンドは**コピペで再実行できる形**で書く（プロンプト記号 `$` は付けない）。
- 結果は要点だけ。長い出力は `measurements/` に置いてパスを書く。
- ベンチのスコアは `scores/log.md` が正。ここには「何をしたか」を書く。

---

## 2026-08-20 (day 1)

### 21:45 前提の確認

インストール済みの isuenv が古く（v0.2 相当、`private-isu` 未対応）、ローカルリポジトリから入れ直した。

```sh
cd ~/ghq/github.com/kyosu-1/isuenv
go install .
isuenv version        # -> isuenv v0.3.0
isuenv problems       # -> private-isu / ubuntu / c7a.large が出ること
```

AWSプロファイルは `personal` (アカウント 738925651667, ap-northeast-1) を使う。
セッションが切れていたら人間が以下を実行する（ブラウザでのサインインが必要）。

```sh
aws login --profile personal
aws sts get-caller-identity --profile personal
```

参考: 使用AMIは catatsuy が公開している `catatsuy_private_isu_amd64_*`（owner 459514135530）。
このとき解決されたのは `ami-09201e964bee13733 (catatsuy_private_isu_amd64_20260524)` / Ubuntu 24.04.4。

### 21:50 環境作成（4ノード）

競技サーバー3台 + ベンチマーカー1台の構成にする。
private-isu 公式の推奨は競技 `c7a.large` / ベンチ `c7a.xlarge` だが、
isuenv は全ノード同一タイプなので既定の `c7a.large` で揃えている。
（ベンチ側がCPU飽和してスコアの頭打ち要因になっていないかは毎回確認する）

```sh
AWS_PROFILE=personal isuenv up private-isu --nodes 4 --ttl 8h
```

結果（IPは毎回変わる）:

| ノード | 役割 | public | private |
| --- | --- | --- | --- |
| private-isu-1 | app + db（初期状態） | 57.183.2.217 | 10.100.0.244 |
| private-isu-2 | 未使用（3台構成用） | 13.192.209.102 | 10.100.0.134 |
| private-isu-3 | 未使用（3台構成用） | 18.183.59.84 | 10.100.0.209 |
| private-isu-4 | ベンチマーカー | 18.177.152.56 | 10.100.0.68 |

`~/.ssh/isuenv_config` が再生成され `~/.ssh/config` からIncludeされるので、
`ssh private-isu-1` がそのまま通る。グローバルIPが変わったら `isuenv ssh private-isu` で貼り直す。

### 21:52 実装をGoに切り替え（ノード1）

AMIの既定は Ruby（`isu-ruby.service` が enabled）。Goに切り替える。

```sh
ssh private-isu-1 '
  sudo systemctl disable --now isu-ruby
  sudo systemctl enable --now isu-go
  systemctl is-active isu-ruby isu-go nginx mysql
  curl -s -o /dev/null -w "%{http_code} %{time_total}s\n" http://localhost/
'
```

結果: `inactive / active / active / active`、トップページ `200` / **3.66s**。
Goバイナリ `webapp/golang/app` はAMIにビルド済みで同梱されている。
Goツールチェインは `/home/isucon/.local/go/bin/go` (go1.26.3)。`PATH` は `/home/isucon/env.sh` 参照。

### 21:55 ベンチマーカーの準備（ノード4）

ベンチ専用機なので、CPUを取られないよう競技側のサービスを止める。

```sh
ssh private-isu-4 'sudo systemctl disable --now isu-ruby nginx mysql memcached'
```

### 21:57 ベースライン計測

```sh
ssh private-isu-4 'sudo -u isucon \
  /home/isucon/private_isu/benchmarker/bin/benchmarker \
  -u /home/isucon/private_isu/benchmarker/userdata \
  -t http://10.100.0.244'
```

結果: `{"pass":true,"score":4140,"success":3992,"fail":0,"messages":[]}`

**ベースライン = 4140**（Go / 1台構成 / 無改善）。

初期データ: users 1000 / posts 10000 / comments 100000、`/var/lib/mysql` は 1.5G。

### 22:00 リポジトリ作成

```sh
mkdir -p ~/ghq/github.com/kyosu-1/private-isu-2026
cd ~/ghq/github.com/kyosu-1/private-isu-2026
git init
```


### 22:05〜22:50 計測ループの構築と改善（詳細は git log と scores/log.md）

道具立てを作ってから、`make bench` → `measurements/` を読む → 1改善1コミット → `make deploy` → `make bench`
を回した。個々の改善内容はコミットメッセージに根拠つきで書いてあるので、ここでは
**環境側でハマった点**だけ残す。

#### ハマった点と対処

| 症状 | 原因 | 対処 |
| --- | --- | --- |
| `${1:?usage: ... {on\|off} ...}` が変な値になる | `${...:?}` のメッセージ内の `}` でパラメータ展開が切れる | メッセージに波括弧を入れない |
| `go build -o app` が permission denied | ssh ユーザー `ubuntu` は `isucon` グループに入っていない | rsync は `--rsync-path="sudo -u isucon rsync"`、ビルドは `sudo -u isucon -H` |
| ssh越しのSQLでバッククォートが消える | リモートシェルがコマンド置換として解釈する | SQLはファイルにして転送し `mysql < file` で流す |
| スロークエリが `/var/lib/mysql/<hostname>-slow.log` に出る | 既定の出力先がホスト名依存 | `SET GLOBAL slow_query_log_file` で固定 |
| MySQL再起動直後のベンチが score 0 | Goアプリのプール接続が死んでおり、最初の `GET /initialize` がそれを掴む | `tools/bench/run.sh` にウォームアップと疎通確認を追加 |
| ディスクが85%まで逼迫 | binlogが1ベンチ110MB、画像ファイルとpostsテーブルが増え続ける | binlog停止、`/initialize` で画像掃除、新規投稿の imgdata をDBに入れない |
| `GET /initialize` が4秒に伸びた | 画像1300件のunlinkが同期実行 | 削除対象の確定は同期、unlink は非同期 |
| 再起動試験が誤って成功扱いになる | sshが繋がっただけで判定しており、再起動前のsshdに繋がっていた | `/proc/sys/kernel/random/boot_id` の変化で判定 |

#### 環境を作り直したときの復元手順

```sh
AWS_PROFILE=personal isuenv up private-isu --nodes 1 --bench   # ベンチノード付き
make hosts        # private IP を hosts.generated.mk に書き出す
make setup        # 計測ツール導入 + Go切替 + マイグレーション + 画像書き出し + 計測ON
make deploy       # ローカルのコードと設定を配布
make bench        # ベースライン確認
```

### 23:08 再起動試験

レギュレーションの「任意のタイミングでのサーバ再起動に耐えること」の確認。

```sh
./tools/bench/restart-test.sh private-isu-1
```

結果: 再起動後も isu-go / nginx / mysql が自動起動し、画像ファイル11105件がディスク上に残り、
ベンチは **209344点 / fail=0** で通過。合格。

### 23:00 ベンチマーカー側の飽和を確認

アプリを最適化していった結果、**負荷をかける側が先に頭打ち**になった。

| | us | sy | idle |
| --- | ---: | ---: | ---: |
| アプリ機 (private-isu-1) | 35% | 27% | **37%** |
| ベンチ機 (private-isu-4) | 78% | 18% | **1〜3%** |

private-isu 公式は競技 `c7a.large` / ベンチ `c7a.xlarge` を推奨しているが、
isuenv は全ノード同一タイプだったため両方 `c7a.large` になっていた。
→ isuenv に `--bench` / `--bench-instance-type` を追加する対応を実施。

### 23:15 isuenv を改修してベンチ専用ノードを別タイプにできるようにした

kyosu-1/isuenv#8 （ブランチ → CI green → merge → v0.4.0）。

```sh
cd ~/ghq/github.com/kyosu-1/isuenv && go install .
isuenv problems | grep private-isu   # BENCH TYPE 列に c7a.xlarge が出ること
```

### 23:18 環境を作り直した（公式推奨構成）

```sh
AWS_PROFILE=personal isuenv down private-isu
AWS_PROFILE=personal isuenv up private-isu --nodes 1 --bench --ttl 6h
#   private-isu-1  c7a.large   app
#   private-isu-2  c7a.xlarge  bench
ssh private-isu-2 'sudo systemctl disable --now isu-ruby nginx mysql memcached'
make hosts
make setup            # 約3分で完全復元（ツール導入/Go切替/配布/マイグレーション/画像1万件書き出し/計測ON）
ssh private-isu-1 'sudo systemctl restart mysql'   # MySQL設定は再起動が必要
make bench
```

**`make setup` 一発で環境が復元できることを実証した。** これが再現性の担保になっている。

このとき見つかった不具合2件（どちらも修正済み）:

- `make setup` の中で `dump-images` が `deploy` より先に走っていた。
  `cmd/dumpimages` はこのリポジトリのコードなので、配布前だと存在しない。
- `make bench` が Makefile の `BENCH` をスクリプトに渡していなかった。
  Make変数は自動ではレシピの環境に入らない。`export` が必要。
  これで存在しないホストにsshしてベンチが空振りし、score 0 として記録された。

### 23:24 ベンチ機を変えた影響（重要）

**同一コミットで 219,520 → 286,936。差の67,416点はすべてベンチ機の性能。**
詳細は `scores/log.md` の冒頭に書いた。23:24 をまたいだスコアは比較できない。

### 23:33 fail=2 の原因究明（画像配信の可視性）

「静的ファイルが正しくありません (GET /image/14170.png)」。アクセスログが決定的だった。

```sh
ssh private-isu-1 'grep "uri:/image/14170" /var/log/nginx/access.log'
#   status:404 apptime:0.031   <- アプリが404
#   status:404 apptime:0.034   <- 2回目も404
#   status:200 apptime:-       <- 以降はnginxがファイルで返す
```

INSERT をコミットしてからファイルを書いていたため、その隙間に別のリクエストが
`GET /` で新着投稿を見つけて画像を取りに来ていた。トランザクションで囲んで解決。

**教訓: 「POST後に即座にGETへ反映」は、自分のレスポンスだけでなく
他のリクエストから見た可視性の話でもある。**

### 23:47 到達点とボトルネックの所在

**340,404点 / fail=0**（ベースライン4140の82倍）。再起動試験も合格済み。

この時点でのボトルネックは**アプリではない**。

```sh
ssh private-isu-1 'ethtool -S enp39s0 | grep allowance'
#   bw_out_allowance_exceeded: 504548   <- EC2が送信帯域超過でシェーピングした回数
```

| 層 | 実測 | 状態 |
| --- | --- | --- |
| ネットワーク送信帯域 | 画像 178,220req / 約57GB / 60秒 = **約7.6Gbps** | **上限に当たっている**（c7a.large） |
| ベンチマーカー | us 66% sy 20% **idle 13%** | 詰まりかけ |
| アプリ機CPU | us 41% sy 33% **idle 23%** | まだ余っている |
| アプリ機ディスク | wa 1% | 問題なし |
| DB | 総実行時間 638秒 → 数十秒 | 問題なし |

`sy` が33%と高いのはユーザーコードではなくカーネルのネットワーク処理。
つまり(1)の裏返しで、送出そのものが重い。

**レギュレーション（1台構成）の範囲では物理上限に近い。**
残る方向は「アプリのCPUを削る」ではなく「送信バイト数を減らす」だが、
画像の内容変更は失格。取れるのは Cache-Control / 304 で再送を減らす手だけで、
これはリクエスト数が減ってスコアが下がる可能性がある
（alp上、画像の3xxは0件＝ベンチは条件付きリクエストを送っていない）。
