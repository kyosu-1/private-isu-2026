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

### (4) `/initialize` との関係（このリポジトリに残っている既知のリスク）

`dbInitialize` は `DELETE FROM posts WHERE id > 10000` を実行するが、**書き出したファイルは消していない**。

- 影響の評価: MySQL 8.0 の AUTO_INCREMENT は再起動をまたいで永続化されるためIDは再利用されにくく、
  さらに `postIndex` は投稿のたびに `saveImageFile` で**同じパスを上書き**する。よって「別の投稿の画像が返る」事故は起きない。
- **残るリスク**: 削除済みID（`id > 10000`）に対するGETが、本来404であるべきところで古いファイルを200で返す。
- **対策（採用するなら計測してから）**: `dbInitialize` に `id > 10000` のファイル削除を足す。
  `/initialize` は10秒以内に終わる必要があるので、**削除に時間がかかっていないかを毎回確認する**
  （実測: `20260820-222724` の `GET /initialize` は 0.306秒。上限10秒に対して十分余裕がある）。

### (5) ディスク容量

画像の実体は1GB超（`tools/deploy/deploy.sh` のコメント）。`make dump-images` は最後に `du -sh` と `df -h /` を出す。
**書き出し後に残容量を必ず見る。** 溢れるとMySQLごと死ぬ。

### (6) デプロイで消さない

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

### 次のボトルネック

After の slow 1位は `SELECT ... FROM posts p JOIN users u ...`（`GET /` の一覧）で **127.6秒 / 全体の62.3%**。
alp 1位も `GET /` で SUM 281秒。→ 次に見るのは [n-plus-one.md](n-plus-one.md) の「JOINが1万行走査している」件。

---

## 5. 同じ手が使える他の対象（このリポジトリでは未着手）

`measurements/20260820-222724/alp.txt` より、**css/js/favicon がまだアプリ（Goの `http.FileServer`）を経由している**:

```
| 5914 | GET | /js/.+       | SUM 11.965 |
| 2957 | GET | /css/.+      | SUM  4.672 |
| 2957 | GET | /favicon.ico | SUM  4.644 |
```

合計約21秒。nginxで直接返せば消える。`etc/isu1/nginx/sites-available/isucon.conf` に追記する形:

```nginx
location ~ ^/(css|js|img)/ {
  root /home/isucon/private_isu/webapp/public/;
  expires 1h;
}
location = /favicon.ico {
  root /home/isucon/private_isu/webapp/public/;
  expires 1h;
}
```

**注意: JS/CSSの内容は変更禁止**なので、minify や結合はしない。**返す経路だけ変える。**
`expires` によるキャッシュヘッダ追加はレスポンスボディを変えないので許容範囲だが、
**ベンチが更新を検知できなくなる副作用があり得る**ので、入れたら必ず `fail=0` を確認する。

---

## チェックリスト

- [ ] 画像のバイト列を一切変換していない
- [ ] 拡張子とMIMEの対応が `imageURL()` と一致している
- [ ] 一時ファイル + `rename` で書いている（書きかけを配信しない）
- [ ] `try_files $uri @app` でフォールバックがある
- [ ] `postIndex` がレスポンス前に同期でファイルを書いている
- [ ] `imgdata` をDBから消していない
- [ ] nginx設定を `etc/isu1/nginx/` に入れて `make deploy` で配る形にした
- [ ] `make dump-images` の `df -h /` で残容量を確認した
- [ ] `deploy.sh` の `--exclude='image/'` が生きている
- [ ] `make restart-test` が通る
- [ ] `GET /initialize` が10秒以内（実測 0.306秒）
