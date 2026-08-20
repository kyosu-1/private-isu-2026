# 競技開始30分の手順書

**上から順に実行する。考えない。** この30分で1点も上がらないが、ここを飛ばすと後の5時間が全部無駄になる。

理由: ISUCONで最も高くつくミスは「計測できないまま improvement を始めること」と「デプロイ経路が壊れていることに終盤で気づくこと」。
両方ともこの30分で潰す。

> このリポジトリの `make` ターゲットを持ち込んでいる前提の手順を右側に併記する。
> 持ち込んでいない場合（初見の問題）は左の生コマンドをそのまま使う。

---

## T+0〜3分 — 触る前に記録する

```sh
# 作業ログを開いて、以降すべてのコマンドを貼っていく
$EDITOR docs/journal.md
```

**規則: 打ったコマンドはその場で `docs/journal.md` に貼る。** 後でまとめて書こうとすると必ず書かない。
理由: 環境を作り直すとき・チームに引き継ぐとき・「さっき何をした？」に答えるときの唯一の正。

SSHが通ることを確認する。

```sh
ssh private-isu-1 'hostname; whoami; date'
```

通らないなら**ここで全部止めて**接続を直す。SSHが不安定なまま進むと、以降の全作業が二重に苦しくなる。

---

## T+3〜8分 — サーバーの全体像を1コマンドで掴む

```sh
ssh private-isu-1 '
  echo "===== OS / CPU / MEM / DISK ====="
  head -2 /etc/os-release; uname -r
  nproc; free -h; df -h /
  echo "===== 起動中のサービス ====="
  systemctl list-units --type=service --state=running --no-pager | head -40
  echo "===== enabled なサービス（再起動後に上がるもの） ====="
  systemctl list-unit-files --state=enabled --no-pager | grep -Ei "isu|nginx|mysql|maria|postgres|redis|memcach|php|app"
  echo "===== LISTENしているポート ====="
  sudo ss -lntp
  echo "===== ディレクトリ ====="
  ls -la /home/isucon/
'
```

**ここで必ず答えを出す5つ:**

| 質問 | 見る場所 | 今回の答え（例） |
| --- | --- | --- |
| 何言語が動いているか | `systemctl list-units` / `list-unit-files --state=enabled` | `isu-ruby` が enabled（初期状態はRuby） |
| DBは何か・どこにあるか | `ss -lntp` の3306 / `bind-address` | MySQL、同一ホストの127.0.0.1 |
| 他にミドルウェアがいるか | `ss -lntp` | memcached 11211（**セッションストア。止めるとログインが壊れる**） |
| マシンの規模 | `nproc` / `free -h` | 2コア / 3.7GB / **swap 0（＝溢れたらOOM Killer）** |
| **ディスクの空き** | `df -h /` | **16GB中の空きが 3.7GB しかなかった。** 画像ファイル化・binlog・スロークエリは全部ここを食う |

**`--state=enabled` を必ず見ること。** 「今動いているか」ではなく「**再起動後に上がるか**」がレギュレーション上の正義
（`docs/reference/public_manual.md`「任意のタイミングでのサーバ再起動に耐えること」）。

### DBの中身を見る

```sh
ssh private-isu-1 'mysql -uisuconp -pisuconp -e "
  SELECT table_name, table_rows,
         ROUND(data_length/1024/1024) AS data_mb,
         ROUND(index_length/1024/1024) AS idx_mb
  FROM information_schema.tables
  WHERE table_schema=\"isuconp\" ORDER BY data_length DESC;"'

# 初期状態のインデックスを控える（何を足したかを後で説明できるように）
ssh private-isu-1 'mysql -uisuconp -pisuconp isuconp -N -e "
  SELECT CONCAT(TABLE_NAME,\".\",INDEX_NAME,\" (\",GROUP_CONCAT(COLUMN_NAME ORDER BY SEQ_IN_INDEX),\")\")
  FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=\"isuconp\"
  GROUP BY TABLE_NAME, INDEX_NAME ORDER BY TABLE_NAME;"'
```

理由: **行数が多いテーブル = スロークエリの主犯候補**、**BLOB列を持つテーブル = 転送量の主犯候補**。
今回は users 1000 / posts 10000 / comments 100000、`posts.imgdata` にBLOB。この時点で `comments` と `imgdata` が要注意だと分かる。

---

## T+8〜11分 — 言語を切り替える

**Go実装があるなら最初に切り替える。** 理由: 後から切り替えると、それまでのRuby/PHPへの改善が全部無駄になる。

```sh
ssh private-isu-1 '
  for svc in isu-ruby isu-node isu-python; do
    systemctl is-enabled $svc >/dev/null 2>&1 && sudo systemctl disable --now $svc || true
  done
  sudo systemctl enable --now isu-go
  sleep 2
  systemctl is-active isu-go nginx mysql
  curl -fsS -o /dev/null -w "GET / -> %{http_code} (%{time_total}s)\n" http://localhost/
'
```

> **このリポジトリ**: `./tools/setup/use-go.sh private-isu-1`（`make setup` に含まれる）

**確認すること:**

- `enable --now` を使う（`start` だけだと再起動で上がらない ＝ **レギュレーション違反**）。
- 旧言語は `disable --now`（止めないとCPUとメモリを食い続ける）。
- `curl` が 200 を返す。**この時点の `time_total` を journal に記録する**（今回 3.66秒）。あとで「何倍になったか」を語る基準になる。
- PHPに切り替える場合は**nginxの設定変更も必要**（`docs/reference/manual.md` 参照）。Goは不要。

---

## T+11〜16分 — コードと設定をgit管理下に置く

**これをやるまで、サーバー上のファイルを1バイトも編集しない。**
理由: 初期状態を失うと「どこを変えたか」が分からなくなり、revertできなくなる。revertできない改善は打てない。

```sh
mkdir -p ~/ghq/github.com/<you>/<contest>-2026 && cd $_
git init

# サーバー側の「正」を取り込む
rsync -az --exclude='app' --exclude='.git' private-isu-1:/home/isucon/private_isu/webapp/golang/ webapp/golang/
rsync -az private-isu-1:/home/isucon/private_isu/webapp/public/ webapp/public/
rsync -az private-isu-1:/home/isucon/private_isu/webapp/sql/    webapp/sql/

# /etc の設定は sudo 経由で読む
mkdir -p etc/isu1
rsync -az --rsync-path="sudo rsync" --exclude='debian.cnf' private-isu-1:/etc/nginx/ etc/isu1/nginx/
rsync -az --rsync-path="sudo rsync" --exclude='debian.cnf' private-isu-1:/etc/mysql/ etc/isu1/mysql/
mkdir -p etc/isu1/systemd
rsync -az --rsync-path="sudo rsync" private-isu-1:/etc/systemd/system/isu-go.service etc/isu1/systemd/

git add -A && git commit -m "baseline: 初期状態"
```

> **このリポジトリ**: `make pull`（= `tools/setup/pull-from-server.sh`）

**要点:**

- **使わない言語の実装は取り込まない**（php/python/node/ruby で合計200MB超になり、rsyncが遅くなる）。
- **`/etc/nginx` と `/etc/mysql` を必ず入れる。** 設定変更もコード変更と同じくgitで管理し、`make deploy` で配る。
- **ビルド成果物（`app`）は除外する。** サーバー側でビルドする。
- コミットメッセージに `baseline:` と書いて、**あとで `git diff baseline..HEAD` で全変更を1画面で見られるようにする**。

### デプロイ経路を先に通しておく（ここが一番大事）

**何も変えていない状態で1回 deploy する。**
理由: 終盤に「デプロイが通らない」と気づくのが最悪。**プレッシャーのない今のうちに壊しておく。**

```sh
make deploy
# ローカル -> rsync -> サーバー側でビルド -> nginx -t -> systemctl restart -> curl で200確認
# まで通ることを確認する
```

通らない典型: パーミッション（SSHユーザーが `/home/isucon` に書けない → `--rsync-path="sudo -u isucon rsync"`）、
Goのパス（`/home/isucon/.local/go/bin/go`）、`nginx -t` の失敗。

---

## T+16〜21分 — 計測ツールを入れて有効化する

```sh
# alp（nginxアクセスログの集計）と pt-query-digest（スロークエリの集計）
ssh private-isu-1 '
  cd /tmp
  curl -fsSL -o alp.tar.gz https://github.com/tkuchiki/alp/releases/download/v1.0.21/alp_linux_amd64.tar.gz
  tar xf alp.tar.gz alp && sudo install -m 0755 alp /usr/local/bin/alp && rm -f alp alp.tar.gz
  sudo apt-get update -qq && sudo apt-get install -y -qq percona-toolkit
  sudo mkdir -p /var/log/mysql && sudo chown mysql:mysql /var/log/mysql
  alp --version; pt-query-digest --version
'
```

> **このリポジトリ**: `./tools/setup/install-tools.sh private-isu-1`（`make setup` に含まれる）

### nginx: LTSVログにする（ローカルで編集 → deploy）

`etc/isu1/nginx/nginx.conf` の `http {}` に:

```nginx
log_format ltsv "time:$time_iso8601"
    "\thost:$remote_addr"
    "\tmethod:$request_method"
    "\turi:$request_uri"
    "\tstatus:$status"
    "\tsize:$body_bytes_sent"
    "\treqtime:$request_time"
    "\tapptime:$upstream_response_time"
    "\tua:$http_user_agent";
access_log /var/log/nginx/access.log ltsv;
```

**`apptime`（＝upstreamの応答時間）を必ず入れる。** `reqtime` と両方あって初めて
「nginxで詰まっているのかアプリで詰まっているのか」を切り分けられる。

### MySQL: スロークエリの出力先を固定し、記録はON/OFFで切り替える

`etc/isu1/mysql/conf.d/zz-isucon.cnf`（ファイル名を `zz-` で始めて最後に読ませる）:

```ini
[mysqld]
slow_query_log      = 0
slow_query_log_file = /var/log/mysql/slow.log
long_query_time     = 0
```

**恒久設定は OFF のままにする。** ON にすると再起動後も全クエリを記録し続けて本番スコアを落とす。
記録の切り替えは実行時に `SET GLOBAL`（MySQL再起動不要）:

```sh
ssh private-isu-1 'sudo mysql -e "
  SET GLOBAL slow_query_log = 0;
  SET GLOBAL slow_query_log_file = \"/var/log/mysql/slow.log\";
  SET GLOBAL long_query_time = 0;
  SET GLOBAL slow_query_log = 1;"'
```

> **このリポジトリ**: `make measure-on` / `make measure-off`

**出力先を明示する理由**: 既定は `/var/lib/mysql/<hostname>-slow.log` で、
ホスト名（＝IP）が変わると解析スクリプトのパスが合わなくなる。

```sh
make deploy    # nginx / mysql の設定をサーバーへ反映
```

---

## T+21〜27分 — ベースラインを計測する

```sh
make bench
```

> 生コマンドで回す場合（ベンチが別ホストにある構成）:
> ```sh
> ssh private-isu-1 'sudo truncate -s 0 /var/log/nginx/access.log; sudo truncate -s 0 /var/log/mysql/slow.log'
> ssh private-isu-4 'sudo -u isucon /home/isucon/private_isu/benchmarker/bin/benchmarker \
>   -u /home/isucon/private_isu/benchmarker/userdata -t http://<APPのprivate IP>'
> ```

**必ず2回回す。** 理由: **ノイズ幅を知らないと、以降の改善が効いたかどうか判定できない。**
今回の実測では、**同一コードで 4140 → 4423（+6.8%）** 振れた。この幅を知らずに「+5%上がった！」と喜ぶと判断を誤る。

**回すたびに `df -h /` も見る。** 画像をファイル化する改善を入れると容量を食い、
容量切れは alp にも slow にも vmstat にも出ないまま競技を終わらせる（この環境では実際に85%まで到達した）。

```sh
ssh private-isu-1 'df -h /; sudo du -sh /var/lib/mysql /home/isucon/private_isu/webapp/public 2>/dev/null'
```

記録すること:

- `score.json` の `score` / `pass` / `fail`（**`fail=0` であることを確認**。ベースラインで既に落ちているなら環境がおかしい）
- `measurements/<ts>/alp.txt` の SUM 上位3つ
- `measurements/<ts>/slow.txt` の Profile 上位3つ
- `measurements/<ts>/vmstat.txt` の `us` / `sy` / `wa` / `id`
- `GET /initialize` の所要時間（**10秒を超えると失格**）

---

## T+27〜30分 — 「改善に入ってよい」線引きの確認

### この5つが全部 YES になるまで、1行もパフォーマンス改善を書かない

- [ ] **1. ベースラインのスコアが `scores/log.md` に記録されている**（`fail=0` / `pass=true`）
- [ ] **2. `measurements/<ts>/` に alp.txt / slow.txt / vmstat.txt が揃っていて、中身が空でない**
- [ ] **3. アプリコード・`/etc` の設定・SQLがローカルgitにコミットされている**（`git log` に baseline コミットがある）
- [ ] **4. `make deploy` が最後まで通り、`curl` が200を返すことを確認済み**
- [ ] **5. 同じコードで2回ベンチを回し、ノイズ幅を把握している**

理由（1つずつ）:

1. **比較対象がなければ「上がった」と言えない。**
2. **どこが遅いか分からなければ、当てずっぽうにしかならない。**
3. **revertできない改善は打てない。** スコアが下がったとき即座に戻せることが、大胆に攻める前提条件。
4. **反映できない改善は存在しないのと同じ。** 終盤に壊れていると気づくのが最悪。
5. **ノイズと効果を区別できないと、効かない改善を採用してしまう。**

> **補足: `make bench` はベンチ前に `GET /` と `GET /initialize` を叩いて200を確認する（ウォームアップ）。**
> ミドルウェアを再起動した直後は、アプリのコネクションプールに死んだ接続が残って
> `pass:false`（スコア0）になることがある。**ミドルウェアを再起動したらアプリも再起動する。**

### YES になったら、最初にやることは決まっている

```
slow.txt の Profile 1位を見る
  -> Rows examine ÷ Rows sent が 100超なら  => インデックス（improvements/indexes.md）
  -> Rows sent が数千なら                    => 全件取得（improvements/n-plus-one.md）
  -> Calls がリクエスト数の2倍超なら          => N+1（improvements/n-plus-one.md）

alp.txt の SUM 1位が静的コンテンツ/画像なら  => 静的化（improvements/static-files.md）
```

今回はこの分岐で**インデックス（4423 → 36013、x8.1）**に入り、次に**画像の静的化（38090 → 50489）**、
**N+1解消（50489 → 75586）**、**`STRAIGHT_JOIN`（84487 → 169403）** と進んだ。
**30分の準備で、最初の2手が自動的に決まる。** それがこの手順書の目的。

---

## 付録: 環境を作り直したときの復旧（1コマンド）

```sh
make hosts        # IPが変わったのでホスト情報を再生成
make setup        # 計測ツール導入 + Go切り替え + migrate + 画像書き出し + 計測ON（冪等）
make deploy       # ローカルの全変更を反映
make bench        # 動作確認
```

**`make setup` に `migrate` と `dump-images` が入っているのは、
「インデックス」と「画像ファイル」が環境を作り直すと消えるから。** どちらもgitのコードだけでは復元されない。
