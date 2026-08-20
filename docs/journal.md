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

