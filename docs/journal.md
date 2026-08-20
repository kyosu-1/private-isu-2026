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

---

### 00:00〜00:20 キャッシュヘッダで帯域の壁を外す（最大の改善）

`/image/` に `expires 1h; add_header Cache-Control "public";` を入れた。

**340,404 → 758,615 (+122.9%)。** 単発として最大の改善。
詳細と、危うく見送りかけた誤った推論は
[docs/playbook/improvements/cache-headers.md](playbook/improvements/cache-headers.md) に独立して書いた。

これで送出バイトが 52.7GB → 2.0GB になり、
ボトルネックがネットワーク帯域からアプリCPUに戻った（app idle 23% → 0%）。

以降の改善:

| 変更 | スコア |
| --- | ---: |
| ユーザーキャッシュに account_name 索引 | 767,638 |
| テンプレートのreflect呼び出しを事前計算に | 803,871 |

### 00:15 プロセス別CPUを測れるようにした（重要）

`top -bn1` は %CPU の差分が取れず全プロセス 0.0% になる。**使ってはいけない。**
`pidstat` に切り替えて `measurements/<ts>/cpu-by-process.txt` に出す。

```sh
make bench   # 自動で取得される
```

初回の結果（2 vCPU = 合計200%）:

| app | mysqld | nginx (worker×2) | memcached |
| ---: | ---: | ---: | ---: |
| 80.7% | 57.5% | 20.6% ×2 | 2.9% |

**これでpprofの読み方が変わった。** pprof の cum% は「アプリ内の割合」であって
「マシン全体の割合」ではない。アプリはマシン全体の約4割しか使っていない。

### 00:20〜00:35 効かなかった3件

[docs/playbook/improvements/negative-results.md](playbook/improvements/negative-results.md) に詳述。

1. **Unixドメインソケット化** → 中立(-0.1%)。戻した
2. **コメント取得のウィンドウ関数統合** → 悪化（DB総実行時間 62秒 → 84秒）。戻した
3. **posts.html の手書きレンダラ** → 測定不能。
   マイクロベンチでは 197µs → 11µs（17.7倍、alloc 3904→1）で確かに速く、
   出力の完全一致も753,122リクエストで検証済み。
   だが実負荷での比重は 7.3 CPU秒 / 120 CPU秒 = 約6% で、ノイズ幅(±7%)より小さかった。
   **残してある**（正しさは検証済みで、理論上は+5〜6%）。

出力の完全一致を確認するツールを追加した。テンプレートに触るなら必ず通すこと。

```sh
make html-save    # 変更前
make deploy
make html-check   # 変更後（代表5経路をdiff）
```

### 00:29〜01:00 連続実行でスコアが半減する問題（**未解決**）

再起動試験のあと複数回計測したところ、**2回目以降が必ず壊れる**ことが分かった。

| | スコア | fail |
| --- | ---: | ---: |
| 1回目（間隔を空けたあと） | 869,580 | **0** |
| 2回目（直後） | 483,262 | **7,383** |
| 3回目（直後） | 468,992 | **7,616** |

失敗メッセージは `リクエストに失敗しました (GET /)` など**接続レベルの失敗**。

#### 潰した仮説（すべて否定された）

| 仮説 | 実測 | 判定 |
| --- | --- | --- |
| ディスク枯渇 | ベンチ中ずっと 1.8〜2.0GB 空き | ✗ |
| EC2の帯域シェーピング | `bw_in/out_allowance_exceeded` が**まったく増えない** | ✗ |
| InnoDBのパージ遅延 | `History list length` = 0 | ✗ |
| アプリのリーク | goroutine 35 / RSS 49MB / fd 39 / MySQL接続 12 | ✗ |
| nginx/アプリのエラー | error.log も journal も空、5xx ゼロ | ✗ |

#### 見つかって直した実問題（ただしこれだけでは解決しなかった）

**memcached の枯渇。**

```
limit_maxbytes  67,108,864   (64MB)
bytes           63,506,336   (95%まで使用)
evictions           72,396   <- セッションが追い出されている
cmd_set            446,138   <- 1ベンチだけでこの量
```

`GET /initialize` はDBを初期化するが memcached は初期化しないため、
実行をまたいでセッションが積み上がる。しかも**1ベンチだけで63.5MB使う**ので
そもそも上限が足りていない。

対処（コミット済み）:
- `dbInitialize` で `memcacheClient.FlushAll()`
- memcached の `-m` を 64 → 256
- `etc/isu1/memcached/` を deploy の配布対象に追加

**教訓: 「初期化」はDBだけではない。状態を持つミドルウェアを全部洗い出すこと。**

ただしこれを直しても連続実行の失敗は再現した（eviction 0 の状態でも 6,976 fail）。

#### 残っている仮説（未検証）

**ベンチマーカー側のエフェメラルポート枯渇。**

```sh
ssh private-isu-2 'ss -s; ss -tan state time-wait | wc -l; sysctl -n net.ipv4.ip_local_port_range net.ipv4.tcp_tw_reuse'
#   timewait 7638          <- ベンチ終了から数分経ってもこれだけ残っている
#   32768 60999            <- 使えるポートは 28,231個
#   2                      <- tcp_tw_reuse=2 はループバック限定。今回は効かない
```

1回のベンチで80万リクエスト以上を投げるので、TIME_WAIT がポート数に対して
無視できない規模で残る。次のベンチがそれを掴めずに接続失敗している、という筋。

**これはアプリの問題ではなく計測環境側の問題**である可能性が高い。
検証は途中で打ち切った。

#### 当面の計測プロトコル

**単発のスコアを信じない。ベンチの間隔を空けて、fail=0 の回だけを採用する。**
`success` だけ見て `fail` を見落とすと、この問題に気づけない
（実際に一度見落とした）。

---

## まとめ（2026-08-21 01:00 時点）

### 到達点

**4,140 → 873,466（211倍）、fail=0、再起動試験合格。**
競技サーバーは一貫してEC2 1台（`c7a.large`）でレギュレーション遵守。
計測64回、コミット50件。すべての改善に `measurements/` の実測根拠がある。

`fail=0` を確認できたスコアの上位:

```
873,466  872,962  872,523  869,639  869,635  869,580  869,401  865,046
```

### この作業で作ったもの

| | |
| --- | --- |
| リポジトリ | `~/ghq/github.com/kyosu-1/private-isu-2026`（GitHubにpush済み） |
| 計測改善ループ | `make bench` 一発でログ初期化→ウォームアップ→ベンチ→alp/slow/vmstat/pidstat収集→`scores/log.md`記録 |
| 環境の完全復元 | `make setup` 一発、約3分 |
| 本番用ドキュメント | `docs/playbook/`（計測・改善の定石・開始30分・終了1時間前・効かなかったこと） |
| Claude Code スキル | `.claude/skills/tuning-isucon/`（スキル有無のA/Bを取って作成） |
| isuenv への機能追加 | `--bench` / `--bench-instance-type`（PR #8、v0.4.0） |

### 環境を落とすとき / 再開するとき

手順は [README.md](../README.md) の「再開する」に書いた。要点だけ:

```sh
# 落とす
make down
AWS_PROFILE=personal isuenv list   # 空であることを確認

# 再開する
AWS_PROFILE=personal isuenv up private-isu --nodes 1 --bench --ttl 6h
ssh private-isu-2 'sudo systemctl disable --now isu-ruby nginx mysql memcached'
make hosts && make setup
ssh private-isu-1 'sudo systemctl restart mysql'
make bench      # fail=0 で85万点前後なら復元成功
```

TTLを付けているので落とし忘れても自動でterminateされるが、**明示的に落とすこと。**

### 次にやるなら

1. **連続実行で壊れる問題の決着**（上記「未解決」）。
   ベンチ機の TIME_WAIT とスコアの相関を取るところで打ち切っている。
   これが解けないと、複数回計測して中央値を取る運用にできない。
2. **アプリCPUの残り**。プロセス別CPUは app 80.7% / mysqld 57.5% / nginx 20.6%×2。
   まだアプリが最大なので、レンダリング以外の削りしろを探す余地はある。
3. **3台構成の練習**（レギュレーション外と明記して別ブランチで）。
   `isuenv up private-isu --nodes 3 --bench` で作れる。

### 追記: 現在のHEADは再起動試験を通していない

最高記録 873,466 を出したのはコミット `59e4b43` で、再起動試験もこのコミットで通っている
（試験自体のベンチは 865,046 / fail=0、873,466 はその後の同一コミットでの計測）。

そのあとに入れた `52ac299`（memcachedの枯渇修正: `-m 64 -> 256` と
`dbInitialize` での `FlushAll`）は、**再起動試験を通していない**。
memcached の設定変更は `/etc/memcached.conf` の書き換えなので再起動後も効くはずだが、
確認はしていない。

```sh
# 環境を作り直したら、改善を再開する前にまずこれを通す
make restart-test
```
