# N+1・全件取得・実行計画

インデックスの次に来る定番。**症状は3つあり、直し方が違う。**

| 症状 | slow.txt での見え方 | 直し方 | このリポジトリでの実測 |
| --- | --- | --- | ---: |
| **全件取得** | 1回のクエリの `Rows sent` が数千〜万 | `WHERE`/`LIMIT` をSQLに移す | 36013 → 38061（+5.7%） |
| **N+1** | 同じクエリの `Calls` がリクエスト数の2倍以上 | IN句でまとめる | 50489 → **75586（+49.7%）** |
| **実行計画が悪い** | `Rows sent` は少ないのに `Rows examine` が万単位 | 駆動表を固定する（`STRAIGHT_JOIN`） | 84487 → **169403（+100.5%）** |

**3つ目が一番効いた。** 「インデックスを張った」「LIMITを付けた」で満足せず、**実行計画を実際に見る**こと。

---

## A. 全件取得（`842800f` / 36013 → 38061）

### 1. どの数字を見て決めたか

`measurements/20260820-221411/slow.txt` の Profile 1位:

```
#    1 0x4858CF4D8CAA743E839C127... 34.4575 34.2%   1293 0.0266  SELECT posts
# Rows sent     9.77k   9.88k   9.82k     <- 1回あたり 9,820行 返している
# Rows examine 19.53k  19.76k  19.65k
SELECT `id`, `user_id`, `body`, `mime`, `created_at` FROM `posts` ORDER BY `created_at` DESC
```

- `examine / sent = 2.0` → **インデックスは効いている。プランの問題ではない。**
- しかし `Rows sent = 9,820行/回`。**アプリは先頭20件（`postsPerPage`）しか表示しない。**
- `Calls 1293` は alp の `GET /` の 1293件と一致 → N+1ではない。
- → **病名は「9,800行を運んでGoが9,780行を捨てている」。手はLIMIT。**

### 2. なぜ素朴にLIMITできないか — ここが本題

元のコード:

```go
db.Select(&results, "SELECT id, user_id, body, mime, created_at FROM posts ORDER BY created_at DESC")
posts, _ := makePosts(results, csrfToken, false)   // Go側で del_flg=0 のユーザーの投稿だけ選び、20件で打ち切る
```

`del_flg = 1` のユーザー（`id % 50 == 0` なので約2%）の投稿がGo側で捨てられる。
**素朴に `LIMIT 20` を付けると、捨てられた分だけ表示件数が20件未満になり、DOM構造が変わって失格する。**

### 3. 結果が変わらないことをどう担保するか

**規則: 絞り込みをSQLに移すときは、「Go側で捨てていた条件」を1つ残らずWHERE句に写してからLIMITを付ける。**

```go
// webapp/golang/app.go  getIndex
"SELECT p.`id`, p.`user_id`, p.`body`, p.`mime`, p.`created_at`"+
    " FROM `posts` p JOIN `users` u ON p.`user_id` = u.`id`"+
    " WHERE u.`del_flg` = 0"+
    " ORDER BY p.`created_at` DESC LIMIT ?"
```

**担保の手順（この順に確認する）:**

1. **捨てていた条件を列挙する。** Go側のループ内の `if ... { continue }` を全部読む。1つでも漏らすと件数が変わる。
2. **並び順が同じか確認する。** `ORDER BY p.created_at DESC` は元と同じ。JOINしても順序は変わらない。
   （同値のときの順序は元実装でも不定なので同値とみなす。厳密にするなら `, p.id DESC` を足す）
3. **JOINで行が増えないことを確認する。** `posts.user_id → users.id` は多対1なので行は増えない。
   **多対多になるJOINで `LIMIT` を付けると件数が壊れる。** 増えるなら `EXISTS` かサブクエリにする。
4. **「絞り込みが常に真」なら省ける。** `GET /@user` は先に `WHERE account_name=? AND del_flg=0` でユーザーを取っているので、
   その投稿は全部 `del_flg=0` 確定。JOIN不要で `LIMIT 20` だけ足せば結果は同じ。
5. **ベンチで確認する。** `fail=0` かつ `pass=true`。DOM構造が変わっていればベンチが落ちる。**`fail > 0` なら理屈が合っていても即revert。**

### 4. 効果（実測）と、そこで生まれた新しい問題

`measurements/20260820-221411` → `measurements/20260820-221826`

| 指標 | Before | After |
| --- | ---: | ---: |
| スコア | 36013 | **38061（+5.7%）** |
| `Rows sent` 合計 | **15.04M** | **221.96k**（**1/68**） |
| `GET /` のクエリ | 34.46秒 / sent 9.82k/回 | **87.74秒** / sent **20**/回、**examine 10.67k/回** |

**転送行数は 9,820 → 20 に激減したのに、クエリの実行時間は 34秒 → 88秒に「増えた」。**
`Rows examine` が 10.67k/回のまま残っている ＝ **20行返すために1万行読んでいる**。
→ このJOINが次の最大のボトルネックになった（`20260820-223357` でDB時間の **70.6%**）。**次のセクションで潰す。**

---

## B. 実行計画が悪い — `STRAIGHT_JOIN`（`47d734e` / 84487 → 169403、**+100.5%**）

### 1. どの数字を見て決めたか

`measurements/20260820-223357/slow.txt`:

```
#    1 0x1D0D566A27752BF3F52EB8CE... 259.7387 70.6%  2421 0.1073  SELECT posts users
   Rows sent     20        <- 必要な行数
   Rows examine  10.67k    <- 実際に読んだ行数     examine/sent = 533
```

**「`LIMIT 20` が付いているのに1万行読んでいる」＝ LIMITが効いていない ＝ 実行計画が悪い。**
インデックスの有無ではなく、**MySQLが選んだ結合順序**の問題。ここでEXPLAINに降りる。

### 2. EXPLAIN ANALYZE で確認する

```sh
./tools/analyze/explain.sh "SELECT p.id, p.user_id, p.body, p.mime, p.created_at \
  FROM posts p JOIN users u ON p.user_id = u.id WHERE u.del_flg = 0 \
  ORDER BY p.created_at DESC LIMIT 20"
```

（`EXPLAIN` と `EXPLAIN ANALYZE` を両方出す。`EXPLAIN` は「計画」、`EXPLAIN ANALYZE` は「実際にかかった時間と行数」）

**判明した計画:**

```
users 全1222行スキャン -> posts 9961行を結合 -> 全件ソート -> LIMIT 20     = 20.8ms
```

オプティマイザが **`users` を駆動表に選んでいた**。
`users` を先に読むと、`posts` の `idx_created_at` の順序が使えなくなり、
**結合結果を全部作ってからソートしてLIMIT** という最悪の形になる。

### 3. 直し方 — 駆動表を固定する

```go
// STRAIGHT_JOIN で posts を駆動表に固定する。
// posts を idx_created_at の逆順スキャンにすると20行取った時点で打ち切れる。
"SELECT p.`id`, p.`user_id`, p.`body`, p.`mime`, p.`created_at`"+
    " FROM `posts` p STRAIGHT_JOIN `users` u ON p.`user_id` = u.`id`"+
    " WHERE u.`del_flg` = 0"+
    " ORDER BY p.`created_at` DESC LIMIT ?"
```

`STRAIGHT_JOIN` は「`FROM` に書いた順で結合しろ」というMySQLの指示。
`posts` を先に読めば `idx_created_at` の逆順スキャンで**20行揃った時点で打ち切れる**。

```
posts を idx_created_at 逆順スキャン -> 1行ずつ users を引いて del_flg=0 を確認 -> 20行で打ち切り  = 0.098ms
```

**EXPLAIN ANALYZE 実測で 20.8ms → 0.098ms（213倍）。**

### 4. 結果が変わらないことの担保

- **`STRAIGHT_JOIN` は結合順序を変えるだけで、結果集合も並び順も変えない。** SQLの意味論は同一。
- ただし**「駆動表が正しい」という前提が崩れると逆効果**になる。
  `posts` の先頭20行の大半が `del_flg=1` のユーザーのものだと、打ち切りまでに多く読むことになる。
  今回は `del_flg=1` が2%なので、平均20〜21行読めば20件揃う（実測 `Rows examine 40.07`）。
- **必ず `EXPLAIN ANALYZE` の実測（`actual time` と `rows`）で確認してからコミットする。** 勘で `STRAIGHT_JOIN` を付けない。

### 5. 効果（実測）

`measurements/20260820-223357` → `measurements/20260820-223635`

| 指標 | Before | After |
| --- | ---: | ---: |
| スコア | 84487 | **169403（+100.5%）** |
| DB Exec time 合計 | 368秒 | **74秒**（1/5.0） |
| Rows examine 合計 | 32.65M | **2.70M**（1/12.1） |
| 1クエリあたり平均 examine | 266.02行 | **10.11行** |
| `GET /` のクエリ | 259.74秒 / 2421 calls / **70.6%** | 4.02秒 / 7200 calls / 5.4% |
| 同 R/Call | 0.1073秒 | **0.0006秒**（**1/179**） |
| 同 **Rows examine/call** | **10.67k** | **40.07**（**1/266**） |
| alp `GET /` AVG | 0.123秒 | **0.008秒** |
| alp `GET /` SUM | 298.264秒 | **57.668秒** |

**このあと slow.txt の Profile 1位は `INSERT posts`（14.2秒 / 19.2%）になった。**
＝ **読み取りのボトルネックが消え、書き込みが主役になった。** ボトルネックは潰すたびに移動する。

---

## C. N+1（`62aa02b` / 50489 → 75586、**+49.7%**）

### 1. 見つけ方 — alp の COUNT と slow の Calls を割り算する

`measurements/20260820-222724`:

```
alp:  GET /  1620件,  GET /posts  360件,  GET /posts/[0-9]+  2138件,  GET /@user  354件
slow: SELECT * FROM comments WHERE post_id=? ...  Calls = 43160
      SELECT COUNT(*) FROM comments WHERE post_id=?  Calls = 45298
      SELECT * FROM users WHERE id=?                 Calls = 108269
```

リクエスト総数（一覧系）は数千なのに、**`users` を10万回引いている**。
元の `makePosts` は1投稿あたり「コメント数(1) + コメント本体(1) + コメント投稿者(N) + 投稿者(1)」を個別に引いていて、
**20件表示で約120クエリ/リクエスト**になっていた（`app.go` の `makePosts` のコメント）。

### 2. 書き換え方 — IN句でまとめてGo側で組み立てる

```go
// 1. 対象のIDをまとめる
postIDs := make([]int, 0, len(results))
for _, p := range results { postIDs = append(postIDs, p.ID) }

// 2. sqlx.In で1回だけ引く
q, args, _ := sqlx.In(
    "SELECT `post_id`, COUNT(*) AS `count` FROM `comments`"+
        " WHERE `post_id` IN (?) GROUP BY `post_id`", postIDs)
db.SelectContext(ctx, &rows, q, args...)

// 3. map に詰めてGo側で突き合わせる
countByPost := map[int]int{}
for _, r := range rows { countByPost[r.PostID] = r.Count }
```

### 3. 結果が変わらないことをどう担保するか

**罠: 投稿ごとの `LIMIT 3` はIN句にまとめると消える。**

元:
```sql
SELECT * FROM comments WHERE post_id = ? ORDER BY created_at DESC LIMIT 3   -- 投稿ごとに3件
```
IN句版は全投稿分のコメントが全部返る。**LIMITはSQLで表現できないのでGo側で再現する。**

```go
q, args, _ := sqlx.In(
    "SELECT * FROM `comments` WHERE `post_id` IN (?)"+
        " ORDER BY `post_id` ASC, `created_at` DESC, `id` DESC", postIDs)
for _, c := range all {
    if !allComments && len(commentsByPost[c.PostID]) >= 3 { continue }
    commentsByPost[c.PostID] = append(commentsByPost[c.PostID], c)
}
```

**担保のポイント:**

1. **`ORDER BY` に `post_id` を先頭に足す。** グループごとに連続して並んでいないと「先頭3件」が正しく取れない。
2. **同値のときの順序を固定する。** `created_at` が同じコメントがあると3件の中身がブレる。`, id DESC` を足して決定的にする。
3. **`allComments` のような分岐を落とさない。** `GET /posts/:id` は全コメントを出す。ここで3件に切ると**DOM構造が変わって失格**。
4. **返す件数が0の投稿を消さない。** map から引いて無ければ空スライス。
   **INNER JOINで潰すと0件の投稿ごと消える**ので、件数が変わる。`LEFT JOIN` かIN句+mapにする。
5. **IN句の要素数に上限を意識する。** `makePosts` は最大20件なので問題ない。
   一方、元の `GET /@user` は**そのユーザーの投稿IDを全部並べた `IN (...)`** を組み立てていた。
   要素数がデータ量に比例して伸びる形は、データが増えた瞬間に壊れる。**数えたいだけならSQL側に寄せる**:

   ```sql
   SELECT COUNT(*) FROM `comments` c JOIN `posts` p ON c.`post_id` = p.`id` WHERE p.`user_id` = ?
   ```

   > 補足（読み間違えやすい数字）: `slow.txt` の Overall にある `Query size max 1.19M` は
   > **IN句ではなく `INSERT posts`（画像BLOB）のもの**（`20260820-221411` の Profile #6、Query size 全体の72%）。
   > **Query size を根拠にするときは、必ず Profile の該当クエリまで降りて確認する。**

### 4. 効果（実測）

`measurements/20260820-222724` → `measurements/20260820-223147`

| 指標 | Before | After |
| --- | ---: | ---: |
| スコア | 50489 | **75586（+49.7%）** |
| **クエリ総数（60秒）** | **618.78k** | **110.89k**（**1/5.6**） |
| QPS | 9.98k | 1.82k |
| `SELECT * FROM users WHERE id=?` | **108,269 calls** | **消滅**（IN版が **7,089 calls**） |
| `SELECT * FROM comments WHERE post_id=?` | 43,160 calls | 消滅（IN版が 7,089 calls） |
| `SELECT COUNT(*) FROM comments WHERE post_id=?` | 45,298 calls | 消滅（GROUP BY版が 7,089 calls） |
| alp `GET /` AVG | 0.174秒 | **0.127秒** |
| alp `GET /` COUNT | 1620 | **2091** |

**`7089` は `makePosts` が呼ばれた回数そのもの。** 「1リクエストあたり120クエリ」が「1リクエストあたり3クエリ」になった。
**より多くのリクエストを捌きながら、DBに投げるクエリの総数が5.6分の1。**

### 5. 確認の仕方

```sh
make deploy && make bench
# slow.txt で対象クエリの Calls が「makePosts の呼ばれる回数と同じ桁」に落ちていること
# score.json が fail=0 / pass=true であること
```

---

## チェックリスト

- [ ] `Rows sent` が数千〜万のクエリを列挙した（＝全件取得）
- [ ] `Calls ÷ 該当URIのリクエスト数` が2以上のクエリを列挙した（＝N+1）
- [ ] `Rows sent` が小さいのに `Rows examine` が万単位のクエリを列挙した（＝実行計画が悪い）
- [ ] **`EXPLAIN ANALYZE` で駆動表と実測時間を確認した**（`./tools/analyze/explain.sh "SELECT ..."`）
- [ ] Go側の `if ... continue` を全部読み、捨てていた条件をWHEREに写した
- [ ] JOINで行が増えないこと（多対1であること）を確認した
- [ ] 投稿ごとの `LIMIT` をGo側で再現した
- [ ] `ORDER BY` にグルーピング列と同値解決の列（`id`）を入れて決定的にした
- [ ] `make bench` で `fail=0` / `pass=true`
