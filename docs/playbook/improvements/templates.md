# 言語レベルの定石（CPUが飽和してから）

**前提: `vmstat` の `us` が高い＝CPUバウンド（計算）だと確認できてから手を出す。**
理由: DBが詰まっている状態でアプリのCPUを削っても、スコアは1%も動かない。この章は**インデックスと静的化を終えた後の章**。

このリポジトリでの実測:

| 改善 | スコア | DELTA | コミット | 計測 |
| --- | --- | ---: | --- | --- |
| **fork/exec のハッシュ計算をやめる** | 75586 → **84487** | **+11.8%** | `c4f721d` | `223357` |
| テンプレートを起動時に1回だけparse | 38061 → 39072 | +2.7%（ノイズ幅内） | `b39e32e` | `222111` |

**この2つは効き方がまったく違う。** 前者はプロセス起動という桁違いに重い操作を消したので明確に効き、
後者はノイズ幅の中に埋もれた。**「言語レベルの定石」を十把一絡げにせず、1回あたりのコストで並べ替えて上から取る。**

```
プロセス起動 (fork/exec)  >>  外部I/O  >>  正規表現コンパイル ≈ テンプレートparse  >  文字列結合
   ~1ms/回                                      ~10us/回                            ~100ns/回
```

---

## 1. テンプレートを毎回パースしない（実施済み）

### 元の実装

```go
// 毎リクエスト、ディスクからHTMLを読んで構文解析していた
template.Must(template.New("layout.html").Funcs(fmap).ParseFiles(
    getTemplPath("layout.html"),
    getTemplPath("index.html"),
    getTemplPath("posts.html"),
    getTemplPath("post.html"))).Execute(w, data)
```

`GET /` 1回につき **4ファイルの read + parse**。テンプレートは競技中に変わらないので、**全部無駄**。

### 直した形（`webapp/golang/app.go`）

```go
var (
    tmplLogin, tmplRegister, tmplIndex, tmplUser,
    tmplPosts, tmplPostID, tmplAdminBanned *template.Template
)

func initTemplates() {
    fmap := template.FuncMap{"imageURL": imageURL}
    tmplIndex = template.Must(template.New("layout.html").Funcs(fmap).ParseFiles(
        getTemplPath("layout.html"), getTemplPath("index.html"),
        getTemplPath("posts.html"), getTemplPath("post.html")))
    // ... 以下同様
}

// ハンドラ側
tmplIndex.Execute(w, data)
```

`main()` の冒頭で `initTemplates()` を1回呼ぶ。

### 安全性の根拠（なぜ結果が変わらないか）

- **parse済みの `*template.Template` の `Execute` は並行実行して安全**（Goの標準ライブラリの保証）。ロックは不要。
- 出力されるHTMLは同一。**DOM構造が変わらない**ので失格条件に触れない。
- テンプレートファイルを編集したら**アプリの再起動が必要**になる。`make deploy` は必ず `systemctl restart isu-go` するので運用上問題ない。
- **`template.New("layout.html")` の名前と `ParseFiles` の順序を元と1文字も変えない。** Goのテンプレートは
  「どのテンプレートがエントリポイントか」を名前で決めるため、ここを変えると出力そのものが変わる。

### 効果（実測）

`measurements/20260820-221826` → `measurements/20260820-222111`

| 指標 | Before | After | 判定 |
| --- | ---: | ---: | --- |
| スコア | 38061 | 39072 | +2.7%（**ノイズ幅内**） |
| 成功リクエスト数 | 35983 | 37009 | +2.9% |
| alp `GET /` AVG | 0.198秒 | 0.200秒 | **変化なし** |
| vmstat us | 52.9% | 53.1% | **変化なし** |
| vmstat sy | 31.4% | 31.7% | **変化なし** |

**alp にも vmstat にも信号が出ていない。** この時点でCPUを食っていたのはテンプレートではなかった、というのが正しい読み。
それでも入れておく理由は、**やる仕事が純粋に減る変更で、リスクがゼロだから**。

---

## 2. 同じ発想で潰せるもの（このリポジトリに実在）

「**毎リクエストやっているが、結果が変わらない処理**」を探す。以下は全部 `webapp/golang/app.go` に今も残っている。

### (a) 正規表現を毎回コンパイルしている

```go
func validateUser(accountName, password string) bool {
    return regexp.MustCompile(`\A[0-9a-zA-Z_]{3,}\z`).MatchString(accountName) &&
        regexp.MustCompile(`\A[0-9a-zA-Z_]{6,}\z`).MatchString(password)
}
```

`regexp.MustCompile` は毎回パターンをコンパイルする。**パッケージ変数に出す**だけで消える。

```go
var (
    reAccountName = regexp.MustCompile(`\A[0-9a-zA-Z_]{3,}\z`)
    rePassword    = regexp.MustCompile(`\A[0-9a-zA-Z_]{6,}\z`)
)
```

pprof で `regexp.compile` / `regexp.(*Regexp).doExecute` が上位なら、これが原因。

### (b) 外部コマンドを起動している（**実施済み・+11.8%**）

これが「言語レベルの定石」の中で唯一、桁で効いた。

#### 元の実装

```go
func digest(ctx context.Context, src string) string {
    out, _ := exec.CommandContext(ctx, "/bin/bash", "-c",
        `printf "%s" `+escapeshellarg(src)+` | openssl dgst -sha512 | sed 's/^.*= //'`).Output()
    return strings.TrimSuffix(string(out), "\n")
}
```

`digest` 1回につき **`bash` + `openssl` + `sed` の3プロセス起動**。
ログイン(`tryLogin`)は `calculatePasshash` → `calculateSalt` で **2回** digest するので、**1ログインで6プロセス**。

#### 根拠（`measurements/20260820-223147/alp.txt`）

```
| 1466 | POST | /login | AVG 0.032 | SUM 47.166 |   <- SUM 4位
```

`GET /posts/[0-9]+`（3805件でSUM 57秒）に匹敵する時間を、**わずか1466件のログインが食っていた**。
1回あたり0.032秒。DBは1クエリ0.0004秒で返しているのに、**プロセス起動だけで80倍の時間を使っている**。

#### 直した形

```go
// openssl dgst -sha512 の出力は入力バイト列のSHA-512を小文字16進で並べたもの。
// Goの crypto/sha512 で完全に同じ文字列が得られる（既存passhashとの互換性は保たれる）。
func digest(ctx context.Context, src string) string {
    sum := sha512.Sum512([]byte(src))
    return hex.EncodeToString(sum[:])
}
```

`escapeshellarg` ごと不要になる（シェルを経由しないのでインジェクションの余地も消える）。

#### 結果が変わらないことをどう担保するか

**passhash はDBに保存済み。ハッシュが1文字でもズレたら全ユーザーがログインできなくなり、fail が大量に出る。**
「たぶん同じ」で入れてはいけない。

1. **実際の `openssl` 出力と突き合わせる。** 空文字・シングルクォート・`$`・バッククォート・UTF-8を含むケースで一致を確認する。
   ssh越しのクオートで事故るので、**スクリプトをファイルにして転送してから実行する**:

   ```sh
   cat > /tmp/cmp.sh <<'SH'
   set -e
   cd /home/isucon/private_isu/webapp/golang
   cat > /tmp/cmp.go <<'GO'
   package main
   import ("crypto/sha512"; "encoding/hex"; "fmt"; "os")
   func main() { s := sha512.Sum512([]byte(os.Args[1])); fmt.Println(hex.EncodeToString(s[:])) }
   GO
   for s in "" "abc" "pa\$\$w'o\`rd" "日本語:テスト"; do
     a=$(printf '%s' "$s" | openssl dgst -sha512 | sed 's/^.*= //')
     b=$(/home/isucon/.local/go/bin/go run /tmp/cmp.go "$s")
     [ "$a" = "$b" ] && echo "OK  $s" || { echo "NG  $s"; echo "  openssl=$a"; echo "  go     =$b"; }
   done
   SH
   scp -q /tmp/cmp.sh private-isu-1:/tmp/cmp.sh && ssh private-isu-1 'bash /tmp/cmp.sh'
   ```

2. **既存ユーザーでログインできることを確認する。** これが唯一の最終判定。

   ```sh
   ssh private-isu-1 "curl -s -o /dev/null -w '%{http_code}\n' -X POST \
     -d 'account_name=mary&password=marymary' http://localhost/login"
   ```

3. **単独コミットにする。** ズレたら即 revert できる形で入れる。

#### 効果（実測）

`measurements/20260820-223147` → `measurements/20260820-223357`

| 指標 | Before | After |
| --- | ---: | ---: |
| スコア | 75586 | **84487（+11.8%）** |
| alp `POST /login` AVG | 0.032秒 | **0.005秒**（**1/6.4**） |
| alp `POST /login` SUM | **47.166秒** | **8.049秒**（**1/5.9**） |
| alp `POST /login` COUNT | 1466 | **1784** |
| alp `POST /login` の SUM 順位 | 4位 | 7位 |

**同じ処理を、プロセスを作らずにやるだけで6分の1。**
`vmstat` の `sy`（system CPU）が高いときは、まずこれを疑う。

### (c) prepared statement を毎回作っている

`measurements/20260820-222724/slow.txt`:

```
#    4 0xDA556F9115773A1A99AA016...   9.3022  4.5% 206478 0.0000  ADMIN PREPARE
```

**20万回のPREPAREで9.3秒（DB時間の4.5%）。** DSNに `interpolateParams=true` を足すとPREPAREが消える。

```go
cfg.Params = map[string]string{
    "charset":           "utf8mb4",
    "interpolateParams": "true",
}
```

**担保**: プレースホルダをクライアント側で埋め込む方式に変わるので、**バイナリ（BLOB）を渡すINSERTの挙動を必ず確認する**
（`postIndex` の `imgdata`）。投稿が壊れると失格級なので、入れたら `make bench` で `fail=0` と、投稿した画像が正しく表示されることを確認する。

### (d) コネクションプールが未設定

`app.go` に `SetMaxOpenConns` / `SetMaxIdleConns` / `SetConnMaxLifetime` の指定が無い。
`database/sql` の既定は `MaxIdleConns=2` なので、**毎リクエストでTCP接続と認証をやり直している可能性がある**。

```go
db.SetMaxOpenConns(128)
db.SetMaxIdleConns(128)
db.SetConnMaxLifetime(0)
```

**判定材料**: pprof で `syscall` / `net.Dial` 系が上位、または `vmstat` の `sy` が高い、または `id` が余っているのにスコアが伸びない。
**MySQL側の `max_connections` を超えると即エラーになる**ので、上げる前に確認する:

```sh
ssh private-isu-1 "mysql -e 'SHOW VARIABLES LIKE \"max_connections\"'"
```

### (e) `SELECT *` をやめる

`getPostsID` は今も `SELECT * FROM posts WHERE id = ?` で、**表示に使わない `imgdata` を毎回引いている**。
必要な列だけ書けば転送量が消える（→ [static-files.md](static-files.md) の「Rows sent=1 なのに1ms」の議論と同じ話）。

---

## 3. 手を出す順序と判断基準

```
1. pprof / vmstat で「CPUバウンド（計算）」を確認する      <- ここを飛ばさない
2. flat 上位10個を見て、上の (a)〜(e) のどれに当たるか決める
3. 1つだけ直して1コミット、make deploy && make bench
4. ±7%以内しか動かなかったら「効かなかった」と記録して次へ
```

**やらないこと:**

- GCパラメータ（`GOGC`）をいじる — アロケーション自体を減らす方が確実で、副作用がない。
- 「なんとなく速そう」なリファクタ — 計測で名前が上位に出ていないものは触らない。
- 複数の言語レベル改善を1コミットにまとめる — 数%の変化はノイズと区別できず、切り分け不能になる。

---

## チェックリスト

- [ ] `vmstat` で CPUバウンド（`us` が高い）であることを確認した
- [ ] pprof の flat 上位に、直そうとしている関数の名前が出ている
- [ ] 「毎回やっているが結果が変わらない処理」であることを確認した
- [ ] 出力（HTML/レスポンス）が1バイトも変わらないことを確認した
- [ ] 1改善1コミットにした
- [ ] `make bench` で `fail=0` / `pass=true`
- [ ] 効果が±7%以内なら「ノイズ」と `scores/log.md` のメモに書いて次へ進んだ
