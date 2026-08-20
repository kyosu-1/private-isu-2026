# ミドルウェア（MySQL / nginx）のチューニング

- 日付: 2026-08-20
- 対象ファイル:
  - `etc/isu1/mysql/conf.d/zz-isucon.cnf`
  - `etc/isu1/nginx/nginx.conf`
  - `etc/isu1/nginx/sites-available/isucon.conf`（静的配信と upstream keepalive のため同時に変更）
- 直前のスコア: 169403（`measurements/20260820-223635` / commit `47d734e`）
- 状態: **適用済み・計測済み**。結果は §8 を参照。
  - MySQL: `c529592` → 185773（`measurements/20260820-224223`、+9.7%）
  - nginx : `54f32c9` → 193350（`measurements/20260820-224430`、+4.1%）

---

## 1. 何を根拠にしたか（実測値）

すべて `measurements/` と ssh 越しの読み取りから取った。**定石はひとつも採用理由にしていない。**

### マシン

| 項目 | 実測 |
| --- | --- |
| CPU | 2 vCPU (c7a.large) |
| RAM | 3791 MB |
| swap | **0**（= 溢れたら swap ではなく OOM Kill） |
| ディスク | nvme0n1 16GB EBS SSD (`rotational=0`)、`/` の空きは **3.7GB しかない** |
| net | `somaxconn=4096`、nginx master の `RLIMIT_NOFILE` ソフト上限が **1024** |

### CPU / IO（`vmstat.txt`）

```
 r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa
10  0      0 326724  39344 2602132    0    0  3220 10988 17186 31207 66 32  1  1
 2  1      0 411008  36732 2515132    0    0  2412 161248 15999 37423 63 33  1  2
```

- `us 65% + sy 31%`、`id 1%` → **CPU飽和**。しかも sy が異常に高い。
- `wa 1〜2%`（ベンチ開始直後だけ 20%台）→ ディスク読み込み待ちはボトルネックではない。
- `bo` が 1秒サンプルで **16万ブロック**まで跳ねる → 書き込みが突発的に暴れている。
- `free` が 100MB台まで落ちる／`cache` 2.6GB → メモリに余裕はない。

### 転送量（`/var/log/nginx/access.log` を `$body_bytes_sent` で集計、1ベンチ60秒）

| 区分 | リクエスト数 | 転送量 | 平均 |
| --- | ---: | ---: | ---: |
| `/image/` | 101,354 | **31,642 MB** | 320 KB |
| `/js/` | 14,490 | 26 MB | 1.8 KB |
| `/`(index) | 8,332 | 19 MB | 2.4 KB（gzip後） |
| `/posts*` | 7,476 | 16 MB | 2.2 KB |
| `/css/` | 7,245 | 11 MB | 1.5 KB |
| `/favicon.ico` | 7,245 | 0.3 MB | - |

→ **バイト数は画像が 99.8%**。**リクエスト数の 17% が css/js/favicon**（画像を除けば約3割）。

### MySQL

| 項目 | 実測 | 意味 |
| --- | --- | --- |
| `INNODB_BUFFER_POOL_STATS.DATABASE_PAGES` | 7280 | 実ワーキングセット = **114MB** |
| `FREE_BUFFERS` | 738 | 128MB のプールがまだ埋まりきっていない |
| `Innodb_buffer_pool_read_requests / reads` | 624,868,488 / 179,004 | ヒット率 99.97% |
| `performance_schema.memory` | **243,208,776 (232MB)** | 全RAMの6%を計装が占有 |
| binlog | `binlog.000016〜20` が各100MB超 | **1ベンチあたり約110MB** |
| `Binlog_cache_disk_use` | 634 | binlog cache が溢れて一時ファイルに落ちた回数 |
| `Innodb_os_log_written` | 341MB / 約6ベンチ | 1ベンチ約 57MB（redo容量は100MB） |
| `Connections` / `Threads_created` | 46,121 / 106 | 接続を使い捨てている（`thread_cache_size=9`） |
| `Com_stmt_prepare` | 979,928 | 1クエリごとに PREPARE している（アプリ側の課題） |
| テーブル | posts 1330MB / comments 11MB / users 0MB | posts の巨大さは `imgdata mediumblob` |

---

## 2. 一番大事な判断：バッファプールを大きくしない

「`innodb_buffer_pool_size` は RAM の 70〜80%」はこのマシンでは**間違い**。理由は2つ。

**(1) InnoDB 側が要らない。**
実測ワーキングセットは 114MB（`DATABASE_PAGES=7280 × 16KB`）で、128MB のプールに
まだ 738 ページの空きがあった。`posts` が 1330MB もあるのは `imgdata`(mediumblob) が
off-page ページに載っているからで、一覧クエリは `id/user_id/body/mime/created_at` しか
読まないため BLOB ページには触らない。何GB積んでもヒット率（既に 99.97%）は動かない。

**(2) ページキャッシュの方が価値が高い。**
画像はすでにファイル化済みで、nginx が `public/image/` の **1.3GB を 1分で 31GB 分**
配信している。この 1.3GB がページキャッシュに丸ごと載っているかどうかで
sendfile が EBS を叩くかが決まる。バッファプールを 2〜3GB にすると
1.3GB の画像がキャッシュから追い出され、31GB の配信がディスク読み込みに化ける。
**しかも swap=0 なので、取りすぎたら swap ではなく OOM Kill で MySQL が死ぬ。**

→ **512MB**（実測 114MB の約4.5倍）に留める。POST /（画像投稿）で 1MB の BLOB が
プールを通過して既存ページを追い出すぶんの余裕として数倍取ってある。

メモリ配分の見積もり（合計 3791MB）:

```
OS + エージェント類(snapd/ssm/journald ...)   250MB
nginx (2ワーカー)                              30MB
Goアプリ                                      300MB  (現状21MB。アップロード時の余裕込み)
memcached                                      64MB  (-m 64)
mysqld のバッファプール以外                    340MB  (現状571MB - P_S 232MB)
innodb_buffer_pool_size + overhead            565MB
------------------------------------------------------
残り = ページキャッシュ                     約 2.2GB  > 画像 1.3GB   ← 収まる
```

---

## 3. 変更内容

### 3-1. MySQL (`etc/isu1/mysql/conf.d/zz-isucon.cnf`)

| 設定 | 変更 | 根拠 |
| --- | --- | --- |
| `innodb_buffer_pool_size` | 128M → **512M** | §2。実測ワーキングセット114MBの4.5倍。ページキャッシュを画像に残す |
| `performance_schema` | ON → **OFF** | `performance_schema.memory` が **232MB**。解析は pt-query-digest と alp でやっており依存していない |
| `innodb_flush_method` | fsync → **O_DIRECT** | ibd 1.4GB がバッファプールとページキャッシュに二重に載るのを止め、ページキャッシュを画像専用に寄せる |
| binlog | ON → **`skip_log_bin`** | 1ベンチ 110MB の fsync 付き書き込み。1台構成でレプリカもPITRも無い。`/` の空きが3.7GBしかなく30回回すとディスクフル |
| `sync_binlog` | 1 → 0 | binlog を戻したときの保険（現状は無意味） |
| `innodb_flush_log_at_trx_commit` | 1 → **2** | §4 で詳述。プロセス再起動・OS再起動には耐える |
| `innodb_redo_log_capacity` | 100M → **512M** | 1ベンチ 57MB の redo。100MBだとチェックポイントが暴れて `bo` が16万まで跳ねる |
| `innodb_io_capacity` / `_max` | 200/2000 → **1000/2000** | 既定200は回転ディスク前提。実体はSSD。gp2でも60秒ならバーストで3000 IOPS出る |
| `thread_cache_size` | 9 → **100** | `Connections=46121`, `Max_used_connections=30` |

### 3-2. nginx (`etc/isu1/nginx/nginx.conf`)

| 設定 | 変更 | 根拠 |
| --- | --- | --- |
| `worker_processes` | auto（据置） | 2 vCPU。増やしても cs（既に3万/秒）が増えるだけ |
| `worker_rlimit_nofile` | (なし) → **65535** | 実測ソフト上限が **1024**。worker_connections と open_file_cache を賄えず 5xx(-10点) を出す |
| `worker_connections` | 768 → **4096** | 1リクエストで「クライアント側 + upstream側」の2スロットを使う。実効768同時接続しかなかった |
| `open_file_cache` | (なし) → **max=12000 inactive=300s / errors off** | 画像10,224ファイルを1分で10万回 open している。sy 31% の一因 |
| `keepalive_requests` | 1000 → **1000000** | 60秒で6万リクエスト。既定だと計測中にTCPを張り直す |
| `upstream app { keepalive 128 }` | (なし) → 追加 | `proxy_pass http://localhost:8080` は毎リクエストで connect/close していた |
| `proxy_buffers` / `proxy_max_temp_file_size 0` | 既定(8 4k) → **8 32k / 一時ファイル禁止** | 32KB超のレスポンスがディスクの一時ファイルに落ちていた |
| `client_body_buffer_size` | 既定(16k) → **2m** | 画像POST(数百KB〜1MB)が `/var/lib/nginx/body` に書き出されていた |
| `access_log` | 無バッファ → **buffer=32k flush=1s** | 17万 write(2)/分。flush=1s は run.sh が直後に alp で読むため |
| `server_tokens` | on → off | おまけ（1レスポンス13バイト × 17万） |
| `gzip_types` | **既定のまま** | §3-4 |
| `aio threads` | **入れない** | §3-4 |

### 3-3. nginx vhost (`etc/isu1/nginx/sites-available/isucon.conf`)

- **`/css/` `/js/` `/img/` `/favicon.ico` を nginx が直接返す。**
  計測で **29,000リクエスト/分（全体の17%）** がこれで、実体は 1.5〜1.9KB の
  静的ファイルなのに全部 Goアプリ（`r.Mount("/", http.FileServer(...))`）まで
  プロキシされていた。`root` は既に `webapp/public/` を指しているので location を
  切るだけで済む。
  **レギュレーション: 配信元を変えるだけで JS/CSS の内容は1バイトも変えていない。**
- `proxy_pass http://app;` に変更（upstream keepalive を効かせる）。
  `proxy_set_header` は「同じ階層で1つでも書くと上位の指定を全部捨てる」ので、
  `Connection ""` と `proxy_http_version 1.1` を各 location にも明示している。
- `listen 80 default_server backlog=4096;`（`somaxconn=4096` に合わせた）。

### 3-4. 検討したが**採用しなかった**もの

| 案 | 不採用の理由 |
| --- | --- |
| `gzip_types` に css/js/json を足す | 転送量の 99.8% は画像で、**画像を gzip するのは CPU の純損**。css/js は1.5〜1.9KB × 29,000件 = 37MB/分（全体の0.1%）で、飽和したCPUを使う価値が無い。HTMLの gzip は既に効いていて平均2.4KBまで縮んでいるので `gzip on` 自体は維持 |
| `aio threads` | `wa` が 1〜2% しかなく sendfile はほぼブロックしていない。逆に 1,700タスク/秒 をスレッドプールに流すと cs（既に3万/秒）が増える。O_DIRECT 化後に wa が上がったら単独で再検討 |
| `innodb_doublewrite = OFF` | 書き込み量は半減するが、失敗時の被害が質的に違う（1秒の消失ではなく **torn page によるリカバリ不能な破損**）。binlog を止めた時点で書き込みの主犯(110MB/ベンチ)は消えるので、割に合わない |
| `skip_name_resolve = ON` | **入れると全滅する。** DSN は `tcp(localhost:3306)` で `mysql.user` には `'isuconp'@'localhost'` しか無い。ONにすると 127.0.0.1 からのTCP接続は `'127.0.0.1'` として照合され認証が全部落ちる。入れるなら先に `CREATE USER 'isuconp'@'127.0.0.1'` か DSN の unix socket 化が必要 |
| `/image/` に `expires` / `Cache-Control` | スコアは「成功したリクエスト数」。画像の 3xx は **0件**でベンチマーカーは条件付きリクエストを使っておらず、304 で軽くなる余地が無い。逆にベンチマーカーがキャッシュして再取得をやめるとリクエスト数が減って**スコアが下がりうる**。効果が読めないので単独計測するまで入れない |
| `multi_accept on` | ワーカーが2本しかない構成では偏りのリスクが効果を上回る |
| `access_log off` | 最終計測で1滴絞るなら手だが、alp で原因を追えなくなる |

---

## 4. 耐久性の判断（レギュレーション）

レギュレーション（`docs/reference/public_manual.md`）の該当箇所:

> 各サーバの設定およびデータ構造は**任意のタイミングでのサーバ再起動**に耐えること
> ベンチマーク実行時にアプリケーションに書き込まれたデータは**再起動後にも取得できる**こと

### `skip_log_bin` → **問題なし**

クラッシュリカバリに使われるのは binlog ではなく InnoDB の redo ログ。
binlog はレプリケーション / PITR のための機能で、単体サーバのデータ永続性には
一切関与しない。切っても上の条件は損なわれない。

### `innodb_flush_log_at_trx_commit = 2` → **許容と判断**

| 値 | コミット時 | 失うもの |
| --- | --- | --- |
| 1（既定） | redo を write + fsync | なし |
| **2（採用）** | redo を write（OSページキャッシュまで）。fsync は毎秒1回 | **OSごと落ちた場合の直近1秒だけ** |
| 0 | 毎秒 write + fsync | mysqld プロセスが落ちただけでも直近1秒 |

2 なら、

- `kill -9 mysqld` → 既に write 済みなので **OS が redo を持っている。失われない**
- `systemctl restart mysql` / `systemctl reboot` → 正常シャットダウンで
  ページキャッシュがフラッシュされる。**失われない**
- 失うのは **電源断 / カーネルパニック**のときの直近1秒だけ

`tools/bench/restart-test.sh` も `sudo systemctl reboot`（＝正常な再起動）で試験している。
レギュレーションが想定しているのは正常な再起動であって電源断ではないので、2 は許容と判断した。

**0 にはしない。** 0 は mysqld のプロセス再起動だけでデータを失い、
「プロセス再起動に耐える」を満たさなくなる。**ここが判断の境界線。**

### `open_file_cache` と「POST が即座に GET に反映される」条件

`open_file_cache_errors off`（既定）を**明示している**。存在しないファイルの結果を
キャッシュしないので、`/image/` の `try_files $uri @app` で「まだファイル化されていない
画像」がアプリに落ちる経路は壊れない。画像ファイルは post id ごとの新しいパスに
`os.WriteFile(tmp)` → rename（アトミック）で作られるため、既存パスの内容が
書き換わることもない。

---

## 5. リスクと「効かなかったら戻す順序」

### 適用時の注意（最重要）

**`tools/deploy/deploy.sh` は MySQL を再起動しない。** `isu-go` の restart と
nginx の reload しかしていない。今回の MySQL 設定のうち動的に変えられるのは
`innodb_buffer_pool_size` だけで、`innodb_flush_method` / `skip_log_bin` /
`performance_schema` / `innodb_redo_log_capacity` は**再起動が必要**。
デプロイ後に別途 `sudo systemctl restart mysql`（または再起動試験）を打つこと。
打たないと「設定したのに何も変わらない」ことになる。

- 再起動でバッファプールは一旦冷えるが、`innodb_buffer_pool_dump_at_shutdown` /
  `_load_at_startup` は既定ON で `ib_buffer_pool` も存在するため自動で暖まる。
- `skip_log_bin` にしても **既存の `binlog.0000xx`（約500MB）は消えない**。
  `/` の空きが 3.7GB しかないので、必要なら手で削ること（サーバ状態の変更なので
  ここでは実施していない）。
- `innodb_redo_log_capacity` を 512M にすると `#innodb_redo` が 512MB 使う（+412MB）。
  binlog を止めて浮くぶんでおつりが来る計算だが、`df` は一度確認すること。

### 壊れうるところ

| リスク | 症状 | 対処 |
| --- | --- | --- |
| **メモリ超過（OOM）** | swap が 0 なので、見積もりが外れると mysqld か Goアプリが **OOM Kill される**。ベンチが全 fail(-20点) になる | `free -m` を見る。`innodb_buffer_pool_size` を 256M に下げる |
| **O_DIRECT でバッファプールミスが重くなる** | `wa` が上がる。`Innodb_buffer_pool_reads` が伸びる | `innodb_flush_method` を `fsync` に戻す |
| **静的ファイルの 404** | `/css/style.css` などが 404。**DOM は変わらないがページ表示が壊れて減点** | `webapp/public/` にファイルが揃っているか確認（`style.css` / `main.js` / `timeago.min.js` / `ajax-loader.gif` / `favicon.ico`）。ダメなら該当 location を消して `location /` のプロキシに戻す |
| **upstream keepalive で 502** | Goアプリ側が idle 接続を先に切ると 502 が出うる（Go の `http.Server` の `IdleTimeout` 既定は `ReadTimeout`、未設定なら無期限なので通常は問題ない） | `keepalive 128` を消すか、`proxy_next_upstream` を検討 |
| **`proxy_max_temp_file_size 0`** | 256KB を超えるレスポンス（＝`/image/` のアプリ fallback）でアプリが同期的に引っ張られる。fallback は新規投稿ぶん（約119件/分）だけなので影響は小さいはず | この行を消す |
| **`open_file_cache` で古いメタデータ** | 画像を上書き更新する運用に変えたら、最大 60秒(`valid`)古い内容を返す | 画像は追記のみなので現状は問題なし。上書きするようになったら `valid` を 1s に |
| **`performance_schema = OFF`** | `performance_schema.*` / `sys.*` を使う調査ができなくなる | `SHOW VARIABLES` / `SHOW GLOBAL STATUS` / `SHOW ENGINE INNODB STATUS` を使う。どうしても必要なら一時的に ON にして再起動 |
| **`access_log buffer=32k flush=1s`** | ベンチ直後に alp が読むまでに吐き切れないと末尾を取りこぼす | 取りこぼしが疑われたら `flush=1s` を外して素の `access_log` に戻す |

### 戻す順序（効果が出ない / 悪化したとき、上から順に剥がす）

1. `innodb_buffer_pool_size` を 512M → 256M（OOM とページキャッシュ圧迫の疑い）
2. `innodb_flush_method` を O_DIRECT → fsync（wa が上がったとき）
3. `innodb_io_capacity` を 1000/2000 → 200/2000（EBS が gp2 でバーストが枯れた疑い）
4. `innodb_redo_log_capacity` を 512M → 100M（ディスクが逼迫したとき）
5. nginx の `upstream keepalive`（502 が出たとき）
6. `proxy_max_temp_file_size 0` と `client_body_buffer_size 2m`
7. `open_file_cache`

**逆に、最後まで残すべきもの**（効果が大きく副作用が小さい）:

- `skip_log_bin`（110MB/ベンチの書き込みとディスクフルの解消）
- 静的ファイルの nginx 直配信（リクエストの17%がアプリに来なくなる）
- `worker_rlimit_nofile 65535`（これが無いと fd 枯渇で 5xx を出す）
- `performance_schema = OFF`（232MB）

---

## 6. この作業で見つかった、ミドルウェアでは直せない課題（アプリ側の宿題）

| 症状 | 実測 | 対処 |
| --- | --- | --- |
| 1クエリごとに PREPARE している | `Com_stmt_prepare = 979,928` | DSN に `interpolateParams=true` を足す。往復が1回減る |
| DB接続を使い捨てている | `Connections = 46,121` / `Max_used_connections = 30` | `db.SetMaxIdleConns(64)` / `db.SetMaxOpenConns(64)` |
| `posts.imgdata` が DB に残っている | posts が 1330MB。1件 INSERT するたび 1MB の BLOB がバッファプールを通過し binlog にも載っていた | 画像はファイルが正で、DB の BLOB はもう読まれていない。列を落とせれば DB は 20MB 級になる（初期化との整合に注意） |
| `sy` が 31% と高い | `cs = 3万/秒` | nginx の upstream keepalive（今回対応）と、上の接続プールで下がるはず。残りは pprof で追う |

## 7. 検証手順（デプロイ担当へ）

```sh
# 1) 配布（MySQLは再起動されない点に注意）
make deploy

# 2) MySQL の設定を効かせる
ssh private-isu-1 'sudo systemctl restart mysql && sleep 3 && systemctl is-active mysql'

# 3) 効いているか確認
ssh private-isu-1 'sudo mysql -e "SHOW VARIABLES WHERE Variable_name IN
  (\"innodb_buffer_pool_size\",\"innodb_flush_method\",\"log_bin\",
    \"innodb_flush_log_at_trx_commit\",\"innodb_redo_log_capacity\",\"performance_schema\")"'
ssh private-isu-1 'free -m; df -h /'

# 4) 静的ファイルが nginx から返っていること（upstream に行っていないこと）
ssh private-isu-1 'curl -sI http://localhost/css/style.css | head -3
                   curl -sI http://localhost/js/main.js    | head -3
                   curl -sI http://localhost/favicon.ico   | head -3'

# 5) ベンチ
make bench

# 6) 見るところ
#    - fail が 0 か（1つでも出たら採用しない）
#    - vmstat の bo のスパイクが消えたか（binlog を止めた効果）
#    - vmstat の sy が下がったか（静的配信 + upstream keepalive の効果）
#    - free -m でメモリに余裕があるか（OOM していないか）
#    - alp で /css/ /js/ /favicon.ico の apptime が空になっているか
```


---

## 8. 適用後の実測（2026-08-20 22:41〜22:45）

### スコア

| コミット | 内容 | スコア | 対直前 | 計測 |
| --- | --- | ---: | ---: | --- |
| `47d734e` | （チューニング前） | 169403 | - | 20260820-223635 |
| `c529592` | MySQL チューニング | **0 (FAIL)** | - | 20260820-224116 |
| `5f94e38` | ベンチ前ウォームアップ追加 | **185773** | +9.7% | 20260820-224223 |
| `54f32c9` | nginx チューニング | **193350** | +4.1% | 20260820-224430 |

合計で 169403 → 193350（**+14.1%**）。

### `c529592` が一度 FAIL した件（設定の問題ではない）

`GET /initialize` が失敗した。原因は **`systemctl restart mysql` の直後にベンチを打った**こと。
Goアプリの `database/sql` プールが再起動前の死んだ接続を握ったままで、
ベンチ最初のリクエストがそれを掴んで落ちた。設定値の問題ではない。
`5f94e38` でベンチ前にウォームアップと疎通確認を入れて解消した。

**教訓: MySQL を再起動したら、必ずアプリに1回リクエストを通してからベンチを打つこと。**
（§5 の「適用時の注意」の通り、`make deploy` は MySQL を再起動しないので、
手で再起動したときにこれが起きる）

### `54f32c9` の `fail=1` について → **nginx の設定が原因ではない**

```
"リダイレクト先URLが正しくありません: expected '^/posts/\d+$', got '/' (POST /)"
```

`saveImageFile()` の一時ファイル名が `<path>.tmp<pid>` で固定だったため、
同じ画像IDに対する保存が並行すると両者が同じ一時ファイルを掴み、
先に rename した方が勝って後続が ENOENT になっていた（アプリ側の競合）。
`postIndex` ではそれがレスポンス未書き込みに化けて、302 を返さずに終わっていた。
`os.CreateTemp` を使う修正で解消済み。

nginx 側の疑い（upstream keepalive でのボディ欠損、`client_body_buffer_size` の変更）は、
`error.log` が空で 502/504 が1件も出ていないことから否定できる。

### 設定が効いていることの確認

```
innodb_buffer_pool_size          536870912   (512M)
innodb_flush_method              O_DIRECT
innodb_flush_log_at_trx_commit   2
innodb_redo_log_capacity         536870912   (512M)
log_bin                          OFF
performance_schema               OFF
thread_cache_size                100
innodb_io_capacity               1000
nginx worker RLIMIT_NOFILE       65535 (soft/hard)   ← 変更前は soft 1024
```

### メモリ（§2 の見積もりの答え合わせ）

| | 変更前 | 変更後 |
| --- | ---: | ---: |
| mysqld RSS | 699 MB | **818 MB** |
| free | 166 MB | 134 MB |
| buff/cache | 2669 MB | **2556 MB** |
| available | 2544 MB | 2402 MB |
| OOM Kill | - | **なし**（`dmesg` に記録なし） |

mysqld は `+384MB(プール) − 232MB(performance_schema) = +152MB` の見積もりに対して
実測 +119MB。ページキャッシュも 2556MB あって画像 1.5GB を十分に載せられている。
**メモリ配分の見積もりは当たっている。**

---

## 9. 残っている時限爆弾：ディスク

**`/` の空きが 3.4GB（77%使用）まで減っている。** 内訳と増え方:

| | サイズ | 増え方 |
| --- | ---: | --- |
| `/home/isucon/private_isu/webapp/public/image` | 1.3GB → **1.5GB** | **ベンチのたびに増える。減らない** |
| `/var/lib/mysql` | 1.4GB → **2.4GB** | redo を 100M→512M にしたぶん(+412MB)。ここは頭打ち |
| `binlog.000025` | 73MB | `skip_log_bin` にしたので**もう増えない**。手で消せる |

危ないのは画像ファイル。`dbInitialize()` は `posts` の id>10000 を消すが
**`public/image/*.{jpg,png,gif}` は消さない**ので、ベンチを回すたびに
投稿ぶん（約119件 × 数百KB ≒ 30〜50MB）が積み上がる。

- 今のペースだと数十回ベンチを回すとディスクフルになり、
  MySQL も画像書き出しも同時に死ぬ（＝全 fail）。
- **競技中は `df -h /` を定期的に見ること。**
- 対策（サーバ状態を変える操作なので、この作業では実施していない）:
  - `sudo rm /var/lib/mysql/binlog.000025`（73MB。`skip_log_bin` 済みなので安全）
  - `/initialize` で id>10000 の画像ファイルも消すようにアプリを直す（本筋）


---

## 訂正 (2026-08-20 23:55)

**`/image/` に `expires` を付けない判断は誤りだった。**

「alpの3xxが0件だからベンチマーカーは条件付きリクエストを使わない」と推論したが、
そもそもキャッシュヘッダを返していなかったのだから3xxが出ないのは当然で、
自分の設定が作った結果を相手の性質だと読み違えていた。

実際に `expires 1h; add_header Cache-Control "public";` を入れた結果:

| | 前 | 後 |
| --- | ---: | ---: |
| `/image/` のリクエスト | 178,220 (200が全件) | 514,236 (**304が505,165件**) |
| 送出バイト(60秒) | 52.7 GB | **2.0 GB** |
| アプリ機 idle | 23% | **0%**（ボトルネックがCPUに戻った） |
| スコア | 340,404 | **758,615 (+122.9%)** |
