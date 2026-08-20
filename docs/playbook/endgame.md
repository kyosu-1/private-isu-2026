# 競技終了1時間前からの手順

**残り1時間になったら守りに入る。** 新規の大きな変更をしない。
理由: ISUCONは最後にベンチが通らなければ**スコア0**。ここから先の期待値は「+数%」より「0点の回避」の方が圧倒的に大きい。

タイムラインは残り時間で書く。**T-60 = 終了1時間前。**

---

## T-60 — 変更を凍結する

```sh
git status              # 未コミットの変更が無いことを確認
git log --oneline | head -10
```

**判断:**

- **未コミットの変更がある** → コミットするか捨てるか、**今すぐ決める**。中途半端な状態でここから先に進まない。
- **効果が未確認の変更が入っている** → `make bench` で確認する。上がっていなければ `git revert`。
- **ここから先、新しい機能・大きなリファクタは書かない。**

### やってよいこと / やってはいけないこと

| やってよい | やってはいけない |
| --- | --- |
| 既に効果を確認した変更の revert | 新しいキャッシュ層の導入 |
| 設定値の微調整（1つずつ、毎回ベンチ） | スキーマの大きな変更 |
| ログのOFF | ミドルウェアの入れ替え |
| 再起動試験 | 未検証のライブラリ追加 |
| 最終ベンチ | 「あと1つだけ」と言って始める30分の改修 |

理由: **残り1時間で入れた変更は、壊れていても気づく時間がない。**

---

## T-55 — 再起動試験（最優先。これを飛ばすな）

レギュレーション（`docs/reference/public_manual.md`）:

> 各サーバの設定およびデータ構造は任意のタイミングでのサーバ再起動に耐えること
> サーバ再起動後にすべてのアプリケーションコードが正常動作する状態を維持すること
> ベンチマーク実行時にアプリケーションに書き込まれたデータは再起動後にも取得できること

```sh
make restart-test
```

これは「reboot → 起動待ち → サービス確認 → ベンチ」まで自動でやる（`tools/bench/restart-test.sh`）。

### 落ちる典型パターンと対処

| 症状 | 原因 | 対処 |
| --- | --- | --- |
| 再起動後に `isu-go` が上がらない | `systemctl start` しただけで `enable` していない | `sudo systemctl enable isu-go` |
| 再起動後にスコアが激減 | プロセス内メモリのキャッシュが空になり、初回リクエストが全部ミス | 起動時にウォームアップする、またはそのキャッシュを捨てる |
| 再起動後に500が出る | 手で起動したデーモン（自作のワーカー等）が上がっていない | systemd unit にして `enable` する |
| 再起動後に画像が404 | ファイルを `/tmp` に置いていた | 永続ディレクトリに置く（`webapp/public/image/`） |
| 再起動後に投稿データが消える | 書き込みをメモリにしか持っていない | DBに書く |
| 再起動後にログインできない | memcached（セッションストア）が上がっていない | `systemctl is-enabled memcached` を確認 |

### 再起動試験の後に必ず確認すること

```sh
ssh private-isu-1 '
  systemctl is-enabled isu-go nginx mysql memcached
  systemctl is-active  isu-go nginx mysql memcached
  curl -fsS -o /dev/null -w "GET / -> %{http_code} (%{time_total}s)\n" http://localhost/
'
```

**`is-enabled` が全部 `enabled` であること。** `is-active` だけ見て安心しない。

**注意: 再起動すると `SET GLOBAL` で入れたスロークエリ設定は消える**（恒久設定は `slow_query_log=0`）。
再起動後も計測したいなら `make measure-on` をやり直す。**最終ベンチではやり直さないのが正解。**

---

## T-40 — 計測ログをOFFにする

```sh
make measure-off
```

理由: `long_query_time = 0` は**全クエリをディスクに書く**。それ自体がスコアを削る。

確認:

```sh
ssh private-isu-1 'sudo mysql -e "SELECT @@slow_query_log, @@long_query_time\G"'
# slow_query_log: 0 であること
```

### 他に切るもの

| 対象 | コマンド | 判断 |
| --- | --- | --- |
| MySQLスロークエリ | `make measure-off` | **必ず切る** |
| pprof（`localhost:6060`） | そのままでよい | 待ち受けているだけでコストはほぼゼロ。**取りに行かなければ影響しない**。ただし不安なら切る |
| nginx access_log | 切るなら `access_log off;` | **原則そのまま**。LTSVは十分軽く、切ると最終ベンチの分析ができなくなる。切る場合は切った後にもう1回ベンチして効果を確認する |
| アプリのデバッグログ | `log.Print` の削除 | エラーログは残す。**ループ内のログだけ消す** |

**規則: 何かを切ったら、必ずもう1回ベンチする。** 「切ったから速いはず」は計測ではない。

---

## T-35 — 最終ベンチを2〜3回回す

```sh
make bench
make bench
make bench
```

**採用するのは「最悪値」で判断する。** 理由: 本番の計測は1回勝負。運の良い回を基準にすると、当日にその値は出ない。

記録:

- 3回とも `pass: true` / `fail: 0` であること
- スコアのばらつき幅
- `GET /initialize` が10秒以内（今回の実測は0.306秒だが、データが増えると伸びる）

---

## 実際に起きた事故と、その場での対処（この環境の実例）

**残り1時間で同じことが起きたら、以下をそのまま使う。**

### 事故1: スコアが突然 0 になった（`pass:false`）

```
{"pass":false,"score":0,"success":0,"fail":0,"messages":["初期化リクエストに失敗しました"]}
```

**原因**: MySQLの設定変更で `systemctl restart mysql` した後、
Goアプリのコネクションプールに**死んだ接続**が残っていた。
ベンチ最初の `GET /initialize` がそれを掴んで失敗した。**設定自体は正しかった。**

**対処（この順に）:**

```sh
# 1. アプリを再起動して死んだ接続を捨てる
ssh private-isu-1 'sudo systemctl restart isu-go'

# 2. 手で疎通を確認する。200でなければベンチを回してはいけない
ssh private-isu-1 '
  curl -s -o /dev/null -w "GET /           -> %{http_code}\n" http://localhost/
  curl -s -o /dev/null -w "GET /initialize -> %{http_code} (%{time_total}s)\n" http://localhost/initialize
'

# 3. 通ったら再計測
make bench
```

**教訓: `pass:false` を見たら、まず「変更が悪い」ではなく「状態が悪い」を疑う。**
即revertする前に**1回だけ**アプリを再起動して再計測する。実例では再計測で 185773 が出た。

### 事故2: `fail=1` が出た（POSTの失敗）

```
"messages":["リダイレクト先URLが正しくありません: expected '^/posts/\\d+$', got '/' (POST /)"]
```

**原因**: 画像保存の一時ファイル名が `<path>.tmp<pid>` で一意でなく、並行保存が `ENOENT` で衝突。
`postIndex` がレスポンスを書かずに `return` し、302を返せなかった。

**対処:**

```sh
# アプリのログを見る。エラーの実物が必ず出ている
ssh private-isu-1 'sudo journalctl -u isu-go -n 200 --no-pager | grep -i "error\|no such file\|panic"'
```

実際にこう出ていた: `app.go:800 rename ../public/image/12767.png.tmp70816 -> no such file or directory`

**教訓: `fail` のメッセージとアプリログを必ず突き合わせる。**
**`fail=1` を「たまたま」で流さない。** POSTの失敗は大幅な減点対象で、
負荷が上がるほど発生確率が上がる（＝本番のほうが悪化する）。

### 事故3: ディスクが85%まで埋まった

**原因**: `/initialize` が投稿を消しても、書き出した画像ファイルが残り続けた。
ベンチ1回で1000件以上投稿されるため、回すたびに増える。
加えて `binlog_format=ROW` により**1ベンチあたり約110MBのbinlog**が生成され、自動削除も効いていなかった。

**対処:**

```sh
ssh private-isu-1 '
  df -h /
  sudo du -sh /home/isucon/private_isu/webapp/public/image /var/lib/mysql
  ls -1 /var/lib/mysql/binlog.* 2>/dev/null | wc -l
'
# binlog を安全に消す（ファイルを rm しない。MySQLに消させる）
ssh private-isu-1 'sudo mysql -e "PURGE BINARY LOGS BEFORE NOW();"'
```

**教訓: 容量切れは alp にも slow にも vmstat にも出ない。** `df -h /` を計測のたびに見る。
**`rm` で binlog を直接消さない**（MySQLのインデックスと食い違って起動しなくなる）。

---

## T-20 — スコアが不安定なときの判断基準

### 判断フローチャート

```
pass:false（score 0）が出た？
  YES -> まず「状態」を疑う。アプリを再起動 -> curl で200を確認 -> 再ベンチ（1回だけ）
          それでも落ちるなら直前の変更を revert
  NO  -> 次へ

fail > 0 が1回でも出た？
  YES -> journalctl でアプリのエラーを確認する。原因が特定できないなら直前の変更を revert。
          「たまたま」で流さない（負荷が上がるほど悪化する種類のバグが多い）
  NO  -> 次へ

3回のスコアの最大と最小の差が ±10% 以内？
  YES -> 正常なばらつき。最悪値を自分のスコアとみなす。ここで終了
  NO  -> 次へ

回を追うごとに下がっている？
  YES -> リソースが枯渇している。
          df -h /        （ディスク。画像ファイル化で溢れていないか）
          free -h        （メモリ。swapが出ていないか）
          vmstat の wa   （IO待ち）
          -> 溢れているなら不要ファイルを消す。原因不明ならサーバーを再起動して仕切り直す
  NO  -> ランダムに振れている。
          -> 直近の「効果が±7%以内だった変更」を revert して、シンプルな状態に戻す
```

### 判断の原則（迷ったらこれ）

| 状況 | 判断 |
| --- | --- |
| **`fail > 0` だがスコアは高い** | **不採用。** 減点は 5xx で -10、リクエスト失敗で -20。安定して低い方が強い |
| スコアが上がったが理由が説明できない | **採用しない。** 再現しない可能性が高く、次の変更の判断基準を壊す |
| スコアが±7%以内で動いた | **ノイズ。効果なしと記録して次へ** |
| 2つの変更を同時に入れて上がった | **切り分けられない。片方ずつ入れ直すか、両方revert** |
| 残り30分で「たぶん効く」案がある | **やらない。** 検証時間がない |
| 残り30分でスコアが下がったまま原因不明 | **直近3コミットをrevertして、確実に動いていた地点まで戻す** |

---

## T-15 — 最終確認チェックリスト

```sh
git status                     # クリーンであること
git log --oneline | head -5    # 最後のコミットが、最後にベンチした状態と一致していること
make info                      # 対象ホストが合っていること
```

```sh
ssh private-isu-1 '
  echo "--- enabled（再起動後に上がるか） ---"
  systemctl is-enabled isu-go nginx mysql memcached
  echo "--- active ---"
  systemctl is-active isu-go nginx mysql memcached
  echo "--- slow query は OFF か ---"
  sudo mysql -e "SELECT @@slow_query_log AS slow_log, @@long_query_time AS lqt\G"
  echo "--- ディスク ---"
  df -h /
  echo "--- 疎通 ---"
  curl -fsS -o /dev/null -w "GET / -> %{http_code} (%{time_total}s)\n" http://localhost/
  curl -fsS -o /dev/null -w "GET /initialize -> %{http_code} (%{time_total}s)\n" http://localhost/initialize
'
```

- [ ] `git status` がクリーン
- [ ] サーバー上のコードが最後のコミットと一致（`make deploy` 済み）
- [ ] `is-enabled` が全部 `enabled`
- [ ] `slow_query_log = 0`
- [ ] ディスク残量に余裕がある
- [ ] `GET /` が200
- [ ] `GET /initialize` が10秒以内
- [ ] 再起動試験を通過済み
- [ ] 最終ベンチ3回すべて `pass: true` / `fail: 0`
- [ ] `scores/log.md` と `docs/journal.md` が最新

---

## T-5 — やってはいけないことの最終確認

**以下は全部「失格」または「0点」に直結する。**

| 禁止 | 根拠 |
| --- | --- |
| レスポンスHTMLのDOM構造を削って軽くする | **失格**（`public_manual.md`「存在するべきDOM要素がレスポンスHTMLに存在しない」） |
| JS/CSSの内容を書き換える（minify・結合含む） | **変更禁止項目** |
| 画像を圧縮・リサイズ・形式変換する | **変更禁止項目**（メディアファイルの内容） |
| URI・ポート・リクエストパスを変える | **変更禁止項目** |
| `GET /initialize` が10秒を超える | **失格** |
| 他のインスタンスに処理を委譲する（DBを別ホストへ、アプリを複数台へ） | **レギュレーション違反**（使えるサーバーは1台） |
| ベンチマーカーに手を入れる／ベンチのIPを特別扱いする | 不正 |
| 再起動で消える状態に依存する（プロセス内キャッシュのみ、手動起動のプロセス） | 再起動試験で落ちる |
| POSTの結果が直後のGETに反映されない遅延書き込み | **採点条件違反** |
| `long_query_time=0` のまま最終ベンチを回す | 自分でスコアを削る |
| 最後の30分に検証していない変更を入れる | 壊れても気づけない |

**最後に1つだけ:**

**「今の状態でベンチが通る」ことが確認できているなら、それ以上何もするな。**
残り時間で触りたくなるのが人情だが、**触らないことが最も期待値の高い行動**である局面が必ず来る。
