# インデックス設計

**最初にやる。他の何よりも効く。** 実測: **4423 → 36013（x8.1）**、ベースライン4140から見れば **x8.7**。
理由: インデックスが無いクエリは1行返すのに全行読む。他のどんな最適化も「全行読む」の前では誤差になる。

- コミット: `99659d3`
- 定義: `webapp/sql/migrations/001_indexes.sql`
- 根拠にした計測: `measurements/20260820-221049/slow.txt`
- 効果を確認した計測: `measurements/20260820-221411/slow.txt`

---

## 1. どの数字を見て決めたか

`measurements/20260820-221049/slow.txt` の Overall と Profile:

```
# Overall: 72.73k total, 26 unique, 944.61 QPS, 8.29x concurrency
# Exec time           638s     1us   187ms     9ms
# Rows sent          1.32M       0   9.77k   19.00
# Rows examine     676.54M       0  97.68k   9.52k        <- 送った行の 512倍 読んでいる

# Rank Query ID                      Response time  Calls R/Call  Item
#    1 0x624863D30DAC59FA16849282... 419.1001 65.6%  3236 0.1295  SELECT comments
#    2 0x422390B42D4DD86C7539A5F4... 161.2168 25.3%  3493 0.0462  SELECT comments
#    3 0x100EC8B5C400F34381F9D7F7...  36.2608  5.7%   256 0.1416  SELECT comments
```

**判断1: 上位3つが全部 `comments` で、合計 616.6秒 / 638秒 = 96.6%。**
（#1+#2 だけで 580.3秒 = 91.0%）
→ **`comments` テーブル1つ直せば、DB時間の9割以上が消える。** 他は見なくていい。

**判断2: 各クエリの examine/sent 比を見る。**

| # | クエリ | Calls | Rows sent (avg) | Rows examine (avg) | **examine/sent** |
| --- | --- | ---: | ---: | ---: | ---: |
| 1 | `SELECT * FROM comments WHERE post_id=? ORDER BY created_at DESC LIMIT 3` | 3236 | 2.55 | **97.66k** | **38,300** |
| 2 | `SELECT COUNT(*) FROM comments WHERE post_id=?` | 3493 | 1 | **97.66k** | **97,660** |
| 3 | `SELECT * FROM comments WHERE post_id=? ORDER BY created_at DESC` | 256 | 9.38 | **97.67k** | **10,400** |

`comments` は初期データ10万行。**`Rows examine ≒ 97.66k ≒ 全行`** ＝ 毎回フルスキャン。
`WHERE post_id = ?` があるのに全行読んでいる時点で、**`post_id` にインデックスが無いことが確定**する。EXPLAINを打つまでもない。

**判断3: 同時に alp と vmstat も一致していることを確認する。**

- `alp.txt`: `GET /` が COUNT 116 / AVG 4.234秒 / SUM 491秒。AVGとP99(5.203)が近い＝全リクエストが一様に遅い。
- `vmstat.txt`: `us = 90.8%`、`wa = 0.4%`、`r` が10〜14に張り付き。**CPUバウンド（計算）**。

「ディスクが遅い」のではなく「CPUで10万行を舐めている」。3つの計測が同じ結論を指したので、インデックスに決めた。

---

## 2. 何を張るか — 列の決め方

**規則: `WHERE` の等価条件の列を先、`ORDER BY` の列を後ろにした複合インデックスを作る。**
理由: 等価条件でB+treeの範囲を絞り、その中が `ORDER BY` の順に並んでいれば、MySQLは**ソートもLIMITも読み進めるだけ**で済む（`Using filesort` が消える）。

実際に入れたもの（`webapp/sql/migrations/001_indexes.sql`）:

```sql
-- #1 #2 #3 を一撃で殺す。post_id で絞り、created_at 順に並んだ状態で読める
ALTER TABLE `comments` ADD INDEX `idx_post_id_created_at` (`post_id`, `created_at`);

-- /@<user> の「コメント数」: SELECT COUNT(*) FROM comments WHERE user_id=?
ALTER TABLE `comments` ADD INDEX `idx_user_id` (`user_id`);

-- GET / と GET /posts の一覧: ORDER BY created_at DESC / WHERE created_at <= ?
ALTER TABLE `posts` ADD INDEX `idx_created_at` (`created_at`);

-- /@<user> の投稿一覧: WHERE user_id=? ORDER BY created_at DESC
ALTER TABLE `posts` ADD INDEX `idx_user_id_created_at` (`user_id`, `created_at`);
```

### 列順を間違えるとどうなるか

`(created_at, post_id)` の順にすると、`WHERE post_id=?` では**先頭列が指定されていないのでインデックスを使えない**。
複合インデックスは**左から順にしか使えない**（leftmost prefix）。だから「等価で絞る列が必ず先頭」。

### 張らない判断

- カーディナリティが低い列単独（`del_flg` のような 0/1）には張らない。全行の半分がヒットするならフルスキャンと変わらない。
- 更新が多いテーブルに張りすぎない。INSERT/UPDATEのたびにインデックスも更新される。
  今回 `posts` に2本足したが、`INSERT posts` は `20260820-221411` で 114 calls / 3.39秒（全体の3.4%）で許容範囲だった。**張った後に slow.txt の INSERT が悪化していないか必ず確認する。**

---

## 3. 適用の手順（コピペ可）

```sh
# 1. マイグレーションを書く（根拠のコメントを必ず付ける）
$EDITOR webapp/sql/migrations/001_indexes.sql

# 2. 適用（冪等。既存インデックスは "Duplicate key name" を成功扱いで飛ばす）
make migrate

# 3. 効果測定
make bench
```

`make migrate` は最後に現在のインデックス一覧を出す。**張ったつもりで張れていない事故がここで分かる。**

サーバー上で確認したいとき:

```sh
ssh private-isu-1 "mysql -uisuconp -pisuconp isuconp -e 'SHOW INDEX FROM comments\G'"
ssh private-isu-1 "mysql -uisuconp -pisuconp isuconp -e 'EXPLAIN SELECT * FROM comments WHERE post_id=1 ORDER BY created_at DESC LIMIT 3\G'"
```

`EXPLAIN` は `key` に張ったインデックス名、`rows` が小さい値、`Extra` に `Using filesort` が**無い**ことを見る。

**より確実なのは `EXPLAIN ANALYZE`（実際に実行した時間と行数が出る）:**

```sh
./tools/analyze/explain.sh "SELECT * FROM comments WHERE post_id=1 ORDER BY created_at DESC LIMIT 3"
```

> **重要: 「インデックスがある」と「インデックスが使われている」は別。**
> このリポジトリでは、インデックスを張り `LIMIT 20` も付けたのに、
> オプティマイザが駆動表を間違えて **20行返すのに1万行走査していた**。
> `STRAIGHT_JOIN` で駆動表を固定したら **84487 → 169403（+100.5%）**。
> → [n-plus-one.md](n-plus-one.md) のB節。**JOINを含むクエリは必ず `EXPLAIN ANALYZE` まで見る。**

### レギュレーション上の扱い

インデックスの作成・削除は**明示的に許可されている**（`docs/reference/public_manual.md`「DBスキーマの変更やインデックスの作成・削除」）。
InnoDBのデータファイルに永続化されるので**サーバー再起動にも耐える**。`ALTER TABLE` は `/initialize` で消えない（`dbInitialize` は `DELETE`/`UPDATE` しかしていない）。

**ただし環境を作り直したら消える。** `make setup` が `make migrate` を含んでいるのはそのため。

---

## 4. 効果の確認（実測、Before/After）

`measurements/20260820-221049` → `measurements/20260820-221411`

### DB全体

| 指標 | Before | After | 変化 |
| --- | ---: | ---: | ---: |
| スコア | 4423 | **36013** | **x8.1** |
| クエリ総数 | 72.73k | 547.02k | x7.5（**処理量が増えた**） |
| QPS | 944.61 | 8.82k | x9.3 |
| Exec time 合計 | 638秒 | **101秒** | **1/6.3** |
| **Rows examine 合計** | **676.54M** | **27.57M** | **1/24.5** |

**7.5倍のクエリを捌きながら、走査行数が24分の1、総実行時間が6分の1。** これがインデックスの効果。

### 対象クエリ

| クエリ | Before | After |
| --- | --- | --- |
| `SELECT * FROM comments WHERE post_id=? ORDER BY created_at DESC LIMIT 3` | 419.1秒 / 3236 calls / **65.6%** | 3.13秒 / 33993 calls / **3.1%** |
| `SELECT COUNT(*) FROM comments WHERE post_id=?` | 161.2秒 / 3493 calls / **25.3%** | 3.01秒 / 35466 calls / **3.0%** |

**10倍の回数を呼ばれて、時間は50分の1以下。** R/Call は 0.1295秒 → 0.0001秒（約1300分の1）。

### エンドポイント（alp）

| URI | Before AVG / SUM | After AVG / SUM |
| --- | --- | --- |
| `GET /` | 4.234秒 / 491.194秒（116件） | **0.184秒** / 237.422秒（1293件） |
| `GET /posts` | 4.212秒 / 80.032秒（19件） | **0.290秒** / 75.351秒（260件） |
| `GET /@user` | 2.117秒 / 78.320秒（37件） | **0.147秒** / 38.194秒（259件） |

### マシン

| | Before | After |
| --- | --- | --- |
| vmstat us | **90.8%** | 50.7% |
| vmstat sy | 2.3% | **31.7%** |
| vmstat id | 6.7% | 16.5% |

**usが半減し、代わりにsyが31%に上がった。** ボトルネックが「MySQLの計算」から「syscall（画像を毎回DBから出してHTTPで返す往復）」へ移動した。
→ 次に打つ手が [static-files.md](static-files.md) だと、この時点で決まっている。

**この1手だけでスコアの8割が決まる。** 迷ったら他の何よりも先にここをやる。

---

## 5. チェックリスト

- [ ] `slow.txt` の Profile 上位のうち、`Rows examine ÷ Rows sent ≧ 100` のものを列挙した
- [ ] `Rows examine` がテーブル全行数に近いことを確認した（＝フルスキャンの証拠）
- [ ] `WHERE` の等価条件の列を先頭、`ORDER BY` の列を後ろにした
- [ ] マイグレーションファイルに**根拠となる計測のパスと数字**をコメントで書いた
- [ ] `make migrate` の最後のインデックス一覧に、張ったものが出ている
- [ ] `make bench` 後の `slow.txt` で、対象クエリが Profile から消えた／順位が落ちた
- [ ] **同じ `slow.txt` で INSERT/UPDATE が悪化していない**
- [ ] **JOINを含むクエリは `EXPLAIN ANALYZE` で駆動表と実測時間まで確認した**
