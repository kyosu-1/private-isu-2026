# DBのBLOBをファイル化して nginx に配信させる

実測: **38090 → 50489（+32.6%）**、コミット `0808021`、計測 `measurements/20260820-222724`。
インデックスの次に大きい一手。

理由: 画像は**アプリが1バイトも加工していないのに、MySQL → Go → nginx → クライアント と3回コピーされている**。
ファイルにしておけば nginx が `sendfile` でカーネル内から直接返す。アプリもDBも一切通らない。

---

## 1. どの数字を見て決めたか

`measurements/20260820-222339/alp.txt`（画像ファイル化の直前、スコア38090）:

```
| COUNT | METHOD | URI                             |  AVG  |   SUM   |  P99  |
| 1196  | GET    | /                               | 0.209 | 249.651 | 0.304 |
| 20607 | GET    | /image/[0-9]+(\.(jpg|png|gif))? | 0.007 | 136.440 | 0.022 |
| 240   | GET    | /posts                          | 0.334 |  80.140 | 0.494 |
```

判断1: **`/image/` は SUM 136秒で全体の2位。** AVG は 0.007秒と安いが、**COUNT が 20607 と桁違い**。
→ 「単価は安いが回数で効く」パターン。**1回を速くするのではなく、経路そのものを外す。**

`measurements/20260820-222339/slow.txt`:

```
#    3 0x19759A5557089FD5B718D44... 12.8899  7.9%  22559 0.0006  SELECT posts
   Rows sent    1
   Rows examine 1
   SELECT * FROM `posts` WHERE `id` = ?
```

判断2: **主キー1行取得、走査1行なのに 22559回 × 0.6ms = 12.9秒。**
プランは完璧。それでも遅いのは **`SELECT *` が `imgdata`（画像BLOB）を毎回引いているから**。走査行数ではなく**転送バイト数**で遅い。

判断3: `Calls 22559` ≒ alp の `/image/` 20607 + `/posts/[0-9]+` 1952 = 22559。**完全一致。**
→ 画像1枚のGETごとにDBを1回叩いている、が確定。

判断4: `vmstat` の `sy = 31.7%`（`20260820-221411`〜）。
アプリの計算ではなく **syscall** でCPUを使っている ＝ **DB往復とHTTPボディ書き出しの回数**が原因。仮説が一致した。

---

## 2. やり方（3点セット。1つでも欠けると壊れる）

### (a) 既存の画像をファイルに書き出す

`webapp/golang/cmd/dumpimages/main.go` → `make dump-images`

```sh
make dump-images       # posts.imgdata を webapp/public/image/<id>.<ext> に書き出す（冪等）
```

要点:

- **DBのバイト列をそのまま `os.WriteFile` する。変換・再エンコードは一切しない。**（レギュレーション: 画像の内容を変えてはいけない）
- 拡張子は `mime` から決める（`image/jpeg → .jpg` / `image/png → .png` / `image/gif → .gif`）。`imageURL()` が生成するURLと一致させる。
- **1万件のBLOBを一度に持たない。** `id` と `mime` を先に引いて、本体は1件ずつ取る（メモリ3.7GBのマシンで落ちる）。
- **既にあるファイルは飛ばす**（冪等）。何度流してもよい。
- **一時ファイルに書いて `rename` する。** 同一ディレクトリ内の rename は原子的なので、**書きかけのファイルが配信されない**。

### (b) nginx に直接返させる

`etc/isu1/nginx/sites-available/isucon.conf`:

```nginx
server {
  listen 80;
  client_max_body_size 10m;
  root /home/isucon/private_isu/webapp/public/;

  # ファイルがあれば nginx が直接返す。無ければアプリに落とす。
  location /image/ {
    try_files $uri @app;
  }

  location @app {
    proxy_set_header Host $host;
    proxy_pass http://localhost:8080;
  }

  location / {
    proxy_set_header Host $host;
    proxy_pass http://localhost:8080;
  }
}
```

**`try_files $uri @app` が肝。** 「あればnginx、無ければアプリ」なので、
書き出し漏れ・新規投稿・タイミング競合のどれが起きても**404を返さない**。

Content-Type は `mime.types` が拡張子から決める（`.jpg → image/jpeg`）。アプリが返していたものと同じ。

### (c) アプリ側を両対応にする

`webapp/golang/app.go`:

```go
const imageDir = "../public/image"

// 書きかけがnginxに配信されないよう、一時ファイルに書いてから rename する
func saveImageFile(id int, mime string, data []byte) error {
    p := imagePath(id, mime)
    if p == "" { return nil }
    if err := os.MkdirAll(imageDir, 0o755); err != nil { return err }
    tmp := fmt.Sprintf("%s.tmp%d", p, os.Getpid())
    if err := os.WriteFile(tmp, data, 0o644); err != nil { return err }
    return os.Rename(tmp, p)
}
```

- **`postIndex`（画像投稿）**: DBにINSERTした後、**レスポンスを返す前に**ファイルを作る。
- **`getImage`（フォールバック）**: nginxが見つけられなかったときだけ来る。DBから復元して**ついでにファイルを作る**（次回からnginxが返す）。

---

## 3. レギュレーション上の注意点（ここを外すと失格・減点）

原典: `docs/reference/public_manual.md`

### (1) 画像の内容を変えてはいけない

> 画像および動画等のメディアファイルの内容（を変更しないこと）

- **リサイズ・再圧縮・WebP変換・EXIF除去は全部アウト。** `imgdata` のバイト列をそのまま書く。
- **拡張子とMIMEの対応を崩さない。** `mime` が `image/png` の投稿を `.jpg` で書くと Content-Type が変わる。
- nginx側で画像を gzip しない（`nginx.conf` の `gzip on` は既定の `gzip_types` が `text/html` のみなので画像は対象外。**`gzip_types` に image/* を足さない**）。

### (2) POSTの直後のGETに反映されている必要がある

> 負荷走行中、POSTしたデータが、POSTへのHTTPレスポンスを返してから即座に関連するURI GETのレスポンスデータに反映されていること

- **ファイル書き込みを非同期・遅延にしてはいけない。** `postIndex` はレスポンス（302リダイレクト）を返す**前に** `saveImageFile` を呼ぶ。
  goroutineに投げる、jobqueueに積む、はここでは使えない。
- 書き込み失敗を握りつぶさない。失敗したらエラーを返す（`log.Print` して `return`）。**壊れたファイルを配信するより落ちた方がマシ。**
- `try_files` のフォールバックがあるので、**万一ファイルが無くてもアプリがDBから返せる**。この二重化が「即時反映」の保険になっている。

### (3) 任意のタイミングの再起動に耐える必要がある

> 各サーバの設定およびデータ構造は任意のタイミングでのサーバ再起動に耐えること
> ベンチマーク実行時にアプリケーションに書き込まれたデータは再起動後にも取得できること

- **ファイルはディスク上にある**ので再起動で消えない。ここはOK。
- **`imgdata` をDBから消してはいけない。** 消すと「画像はファイルにしかない」状態になり、
  ファイルを消す事故・環境再作成で復元不能になる。今回の実装は**DBにもファイルにも両方置く**（INSERTは従来通り）。
- **`/etc/nginx` の変更を必ずローカルgit（`etc/isu1/nginx/`）に入れる。** サーバー上で直接書いたものは `make deploy` で上書きされて消える。
- **`make restart-test` を必ず通す**（再起動 → サービス起動 → ベンチ）。

### (4) `/initialize` で「消す側」も実装する（**実際にディスクが85%まで埋まった**）

`dbInitialize` は `DELETE FROM posts WHERE id > 10000` を実行するが、**書き出したファイルは消えない**。

**実際に起きたこと**: ベンチ1回で1000件以上が投稿されるため、ベンチを回すたびに画像ファイルが積み上がり、
**15GBのディスクが85%まで埋まって、あと数回で競技続行不能になる**状態になった（`f63f90e`）。

**対策**（`app.go` の `cleanupImageFiles`、`getInitialize` から呼ぶ）:

```go
// 初期データの範囲外(id > 10000)の画像と、書きかけの一時ファイルを消す。
// 消すのは「既に消えた投稿の画像」だけなので採点に影響しない。
func cleanupImageFiles() {
    entries, err := os.ReadDir(imageDir)
    if err != nil { return }
    for _, e := range entries {
        name := e.Name()
        if strings.HasPrefix(name, ".tmp-") {          // 書きかけも掃除する
            os.Remove(filepath.Join(imageDir, name)); continue
        }
        id, err := strconv.Atoi(strings.TrimSuffix(name, filepath.Ext(name)))
        if err != nil { continue }
        if id > 10000 { os.Remove(filepath.Join(imageDir, name)) }
    }
}
```

**注意点:**

- **`/initialize` は10秒以内**。ファイル削除を足したら所要時間を毎回確認する
  （実測: `20260820-222724` で 0.306秒。1万ファイルの `ReadDir` + 削除でも余裕がある）。
- 消すのは**DBから消えたID（`id > 10000`）だけ**。初期データ（`id <= 10000`）を消すと画像が返らなくなる。
- **`df -h /` を計測のたびに見る。** 「ファイル化」は容量と引き換えの最適化であり、
  容量が尽きた瞬間にMySQLごと死ぬ。**slow.txt にもalpにも出てこない死に方**なので、意識して見に行くしかない。

**続き: この掃除処理が今度は10秒制限に近づいた（`31204bd`、189038 → 195249）**

`measurements/20260820-224754/alp.txt` で **`GET /initialize` が最大 4.016秒**になった（初期状態は0.013秒）。
1300件の `unlink` を同期実行していたため。**10秒を超えるとスコアが無効。**

```go
// 削除対象の一覧は「同期的に」確定させ、unlink だけを非同期にする
targets := collectObsoleteImages()   // 同期
go func() { for _, p := range targets { os.Remove(p) } }()   // 非同期
```

**ここを間違えると失格する:**

> **一覧を非同期側で数え直してはいけない。**
> ベンチ開始直後に投稿された画像まで `id > 10000` に該当して消してしまい、
> **POST直後のGETが404になって採点条件違反になる。**

「非同期にしてよいのは、**対象が確定した後の実行だけ**」。判定を非同期側に持ち込まない。

### (5) 一時ファイル名は**呼び出しごとに一意**でなければならない（**fail=1 を出した実際のバグ**）

```go
// ダメな例（実際にベンチを落とした）
tmp := fmt.Sprintf("%s.tmp%d", p, os.Getpid())    // PIDはプロセス内で常に同じ
```

**何が起きたか**: 同じ画像IDへの保存が並行すると、両者が**同じ一時ファイル**を掴む。
先に `rename` した方が勝ち、後続は `ENOENT`（no such file or directory）で失敗する。
`postIndex` ではその失敗が「レスポンスを何も書かずに `return`」になり、302を返さないため

```
リダイレクト先URLが正しくありません: expected '^/posts/\d+$', got '/' (POST /)
```

という **`fail=1`** になった（`measurements/20260820-224430`、alp の `POST /` に 2XX が1件だけ混ざっているのが痕跡）。
**POSTの失敗は大幅な減点対象**なので、これは1件でも許容できない。

**正しい形:**

```go
f, err := os.CreateTemp(imageDir, ".tmp-")   // 名前の一意性はOSが保証する
if err != nil { return err }
tmp := f.Name()
defer os.Remove(tmp)                          // rename 成功後は既に無いので害はない
if _, err := f.Write(data); err != nil { f.Close(); return err }
if err := f.Close(); err != nil { return err }
if err := os.Chmod(tmp, 0o644); err != nil { return err }  // CreateTemp は 0600 で作る
return os.Rename(tmp, p)                      // 既存ファイルがあっても上書きで成功する
```

**教訓:**

- **`os.Getpid()` は一意性の担保にならない。** 一意にしたいなら `os.CreateTemp`。
- **`CreateTemp` は 0600 で作る。** `Chmod` しないと nginx（www-data）が読めず404になる。
- **エラーを握りつぶさず、かつレスポンスを必ず書く。** 「何も書かずに return」は 200 になり、ベンチが期待する302と食い違う。
- **この種のバグは負荷をかけないと出ない。** `fail=1` を「たまたま」で流さず、必ず原因を突き止める。

### (6) ディスク容量

画像の実体は1GB超（`tools/deploy/deploy.sh` のコメント）。`make dump-images` は最後に `du -sh` と `df -h /` を出す。
**書き出し後に残容量を必ず見る。** 溢れるとMySQLごと死ぬ。

### (7) デプロイで消さない

`public/image/` は**サーバー側にしか存在しない実体**（gitに入れない）。
`tools/deploy/deploy.sh` は `rsync --delete --exclude='image/'` で除外している。
**この exclude を外すと deploy のたびに全画像が消える。**

---

## 4. 効果（実測 Before/After）

`measurements/20260820-222339`（38090） → `measurements/20260820-222724`（50489）

### alp

| URI | Before | After |
| --- | --- | --- |
| `GET /image/...` COUNT | 20607 | **29421**（+43%、それだけ捌けるようになった） |
| `GET /image/...` AVG | 0.007秒 | **0.000秒** |
| `GET /image/...` **SUM** | **136.440秒** | **2.089秒**（**1/65**） |
| `GET /image/...` P99 | 0.022秒 | **0.001秒** |
| `GET /image/...` SUM順位 | **2位** | **12位**（ボトルネックから消えた） |

### slow

| クエリ | Before | After |
| --- | --- | --- |
| `SELECT * FROM posts WHERE id=?` | 12.89秒 / **22559 calls** / 7.9% | 2.75秒 / **2138 calls** / 1.3% |

`2138` は alp の `GET /posts/[0-9]+`（2138件）と一致。**画像GETはDBを1回も叩かなくなった。**

### マシン

| | Before (`222339`) | After (`222724`) |
| --- | ---: | ---: |
| vmstat us | 55.4% | 55.0% |
| vmstat sy | **31.8%** | **26.2%** |
| vmstat wa | 1.9% | 3.0% |
| vmstat id | 11.3% | **16.2%** |

**syscall（`sy`）が31.8% → 26.2%に下がった。** 仮説（画像の往復がsyscallを食っている）が数字で裏取りできた。
`wa` が 1.9% → 3.0% に増えているのは、画像をページキャッシュ経由でディスクから読むようになったため。この程度なら問題ない。
`id` が16%残っている＝**まだマシンは飽和していない**。

### 次のボトルネック（ボトルネックは潰すたびに移動する）

After の slow 1位は `SELECT ... FROM posts p JOIN users u ...`（`GET /` の一覧）で **127.6秒 / 全体の62.3%**。
alp 1位も `GET /` で SUM 281秒。
→ 実際に次に効いたのは [n-plus-one.md](n-plus-one.md) の **N+1解消（+49.7%）→ `STRAIGHT_JOIN`（+100.5%）** だった。

---

## 5. 同じ手を css/js/favicon にも適用する（`54f32c9` / 185773 → 193350、+4.1%）

### 根拠

`measurements/20260820-224223/alp.txt`:

```
| 14980 | GET | /js/.+       | SUM 10.644 |
|  ---- | GET | /css/.+      |            |
|  ---- | GET | /favicon.ico |            |
```

1ベンチ（60秒）で **css/js/favicon が約29,000リクエスト（全体の17%）**。
画像を除いた「アプリに来る可能性のあるリクエスト」で見れば**約3割**がこれ。
実体は 1.5〜1.9KB の静的ファイルなのに、**全部 Goアプリ（`http.FileServer`）までプロキシされていた**。

### 直した形（`etc/isu1/nginx/sites-available/isucon.conf`）

```nginx
# root からそのまま返す。location ブロックは空でよい（root は server で指定済み）
location /css/ { }
location /js/  { }
location /img/ { }
location = /favicon.ico { log_not_found off; }
```

**レギュレーション: 配信元を変えるだけで JS/CSS の内容は1バイトも変えていない。**
（内容の変更は失格。**minify・結合・gzip圧縮率の変更のようなことは絶対にしない**）

### 同時に入れた nginx チューニング（すべて計測が根拠）

| 設定 | 根拠 | 効果 |
| --- | --- | --- |
| `upstream app { keepalive 128; }` + `proxy_http_version 1.1` + `proxy_set_header Connection "";` | `sy` 31% の一因が毎リクエストの `127.0.0.1:8080` への connect/close | TCP接続の作り直しが消える |
| `open_file_cache max=12000` / `errors off` | 画像1万ファイルへの `open/fstat/close` | syscallが消える。**`errors off` は必須**（404をキャッシュすると `try_files` の未書き出し画像がPOST直後に返らなくなる＝**採点条件違反**） |
| `aio threads` | ワーカーが2本しかなく、1本がsendfileでブロックすると処理能力が半減 | ページキャッシュに無い画像でも止まらない |
| `worker_rlimit_nofile 65535` / `worker_connections 4096` | 既定の1024fd・768接続では **too many open files で5xx（-10点）** | エラー由来の減点を防ぐ |
| `proxy_buffers 8x32k` / `proxy_max_temp_file_size 0` / `client_body_buffer_size 2m` | レスポンスと画像アップロードをディスク一時ファイルに落とさない | 無駄なディスクI/Oが消える |
| `access_log buffer=32k flush=1s` | 17万回の `write(2)` | 書き込み回数が1/100以下 |
| `gzip_types` は**既定のまま** | 転送量の99.8%が圧縮済み画像 | **足すとCPU（既に飽和）を食うだけで有害** |

### `Cache-Control` / `expires` を**あえて入れていない**理由

**スコアは「成功したリクエスト数」で決まる。**
アクセスログ上、画像の3xxは0件でベンチマーカーは条件付きリクエスト（`If-Modified-Since`）を使っていないので、
**304で軽くなる余地が無い。** 一方、ベンチマーカーが `Cache-Control` を見て再取得をやめると、
**リクエスト数が減ってそのままスコアが下がりうる。**

→ **効果が読めないものは、単独で計測するまで入れない。** 「定石だから」で入れない。

### 結果（実測）

| 指標 | Before (`224223`) | After (`224430`) |
| --- | ---: | ---: |
| スコア | 185773 | **193350（+4.1%）** |
| alp `GET /image/` COUNT | 108,241 | **110,357** |
| alp `GET /` AVG | 0.007秒 | **0.006秒** |
| `fail` | 0 | **1** ← nginxのせいではなく、[(5)の一時ファイル競合](#5-一時ファイル名は呼び出しごとに一意でなければならないfail1-を出した実際のバグ) |

**+4.1% はノイズ幅（±7%）の中にある。** ミドルウェアのチューニングは**伸びが小さいのに事故率が高い**
（この回で `fail=1`、直前の回で `pass:false`）。**アプリとクエリを直し切ってから、最後に触る。**

## チェックリスト

**内容の同一性（失格に直結）**

- [ ] 画像のバイト列を一切変換していない（リサイズ・再圧縮・形式変換なし）
- [ ] 拡張子とMIMEの対応が `imageURL()` と一致している
- [ ] JS/CSSは**配信元だけ**変え、内容（minify/結合含む）は変えていない
- [ ] `gzip_types` に `image/*` を足していない

**即時反映（採点条件）**

- [ ] `postIndex` がレスポンスを返す**前に**同期でファイルを書いている
- [ ] `try_files $uri @app` でフォールバックがある
- [ ] `open_file_cache` に `errors off` を付けている（404をキャッシュさせない）
- [ ] `imgdata` をDBから消していない

**並行性**

- [ ] 一時ファイル名が `os.CreateTemp` で**呼び出しごとに一意**
- [ ] `CreateTemp` の 0600 を `Chmod 0644` に直している（nginxが読めるように）
- [ ] 失敗パスでも必ずレスポンスを書いている（302を落とさない）

**容量と再起動**

- [ ] `/initialize` が `id > 10000` の画像と `.tmp-*` を掃除している
- [ ] `GET /initialize` が10秒以内（実測 0.306秒）
- [ ] `make dump-images` / 計測のたびに `df -h /` で残容量を確認した
- [ ] `deploy.sh` の `--exclude='image/'` が生きている
- [ ] nginx設定を `etc/isu1/nginx/` に入れて `make deploy` で配る形にした
- [ ] `make restart-test` が通る
