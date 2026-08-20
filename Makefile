.DEFAULT_GOAL := help
SHELL := /bin/bash

# ---- 対象ホスト -------------------------------------------------------------
# isuenv が振ったssh設定(~/.ssh/isuenv_config)のHost名をそのまま使う。
# private IP は毎回変わるので `make hosts` で hosts.generated.mk に書き出す。
APP     ?= private-isu-1
BENCH   ?= private-isu-4
# 3台構成に移るときは APP_HOSTS を増やす（deployの配布先）
APP_HOSTS ?= $(APP)

-include hosts.generated.mk
TARGET_IP ?= $(shell ssh -o ConnectTimeout=5 $(APP) 'hostname -I | awk "{print \$$1}"' 2>/dev/null)

# tools/ 配下のスクリプトは環境変数で対象ホストを受け取る。
# Make変数は自動ではレシピの環境に入らないので明示的にexportする。
# （これを忘れてスクリプト側の既定値が使われ、存在しないホストにsshしてベンチが空振りした）
export APP
export BENCH
export APP_HOSTS
export TARGET_IP

# ---- サーバー上のパス -------------------------------------------------------
REMOTE_ROOT := /home/isucon/private_isu
REMOTE_APP  := $(REMOTE_ROOT)/webapp
GO          := /home/isucon/.local/go/bin/go
SERVICE     := isu-go

TS := $(shell date +%Y%m%d-%H%M%S)

# =============================================================================
help: ## このヘルプ
	@grep -hE '^[a-zA-Z0-9_.-]+:.*?## ' $(MAKEFILE_LIST) \
	  | awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

# ---- 環境 -------------------------------------------------------------------
.PHONY: hosts
hosts: ## isuenvの現況からホスト情報を再生成する（IPが変わったら実行）
	@./tools/setup/gen-hosts.sh

.PHONY: status
status: ## 稼働中の環境とTTLを表示
	@AWS_PROFILE=$${AWS_PROFILE:-personal} isuenv list

.PHONY: ssh
ssh: ## アプリサーバーにSSH
	@ssh $(APP)

.PHONY: down
down: ## 環境を破棄する
	@AWS_PROFILE=$${AWS_PROFILE:-personal} isuenv down private-isu

# ---- 初期セットアップ（環境を作り直したら1回だけ） --------------------------
.PHONY: setup
# deploy を migrate/dump-images より先に回すこと。
# dump-images はこのリポジトリの cmd/dumpimages をサーバー上でビルドして使うので、
# コードを配る前に呼ぶと「そんなパッケージは無い」で落ちる。
setup: ## 環境を作り直したあとの初期化を全部やる（冪等）
	@./tools/setup/install-tools.sh $(APP_HOSTS)
	@./tools/setup/use-go.sh $(APP_HOSTS)
	@$(MAKE) deploy
	@$(MAKE) migrate
	@$(MAKE) dump-images
	@$(MAKE) measure-on
	@echo "==> setup 完了。make bench でベースラインを取る。"

.PHONY: measure-on
measure-on: ## nginx LTSVログ + MySQLスロークエリ(long_query_time=0)を有効化
	@./tools/setup/measure.sh on $(APP_HOSTS)

.PHONY: measure-off
measure-off: ## 計測ログを止める（最終スコア狙いのベンチ前に実行）
	@./tools/setup/measure.sh off $(APP_HOSTS)

# ---- デプロイ ---------------------------------------------------------------
.PHONY: deploy
deploy: ## ローカルの変更を配布してビルド・再起動（ローカルが正）
	@./tools/deploy/deploy.sh $(APP_HOSTS)

.PHONY: pull
pull: ## サーバーの状態をローカルに取り戻す（緊急時のみ）
	@./tools/setup/pull-from-server.sh $(APP)

# ---- 計測ループ -------------------------------------------------------------
.PHONY: bench
bench: ## ログ初期化 → ベンチ → 解析 → 記録 まで一気にやる（メインの入口）
	@./tools/bench/run.sh

.PHONY: bench-only
bench-only: ## ベンチだけ回す（解析・記録なし）
	@ssh $(BENCH) 'sudo -u isucon $(REMOTE_ROOT)/benchmarker/bin/benchmarker \
	  -u $(REMOTE_ROOT)/benchmarker/userdata -t http://$(TARGET_IP)'

.PHONY: analyze
analyze: ## 直近のログをその場で解析して表示（ベンチなし）
	@./tools/analyze/analyze.sh

.PHONY: alp
alp: ## アクセスログをalpで集計
	@./tools/analyze/alp.sh $(APP)

.PHONY: slow
slow: ## スロークエリをpt-query-digestで集計
	@./tools/analyze/slow.sh $(APP)

.PHONY: pprof
pprof: ## 稼働中アプリのCPUプロファイルを取得（要 pprof 有効化）
	@./tools/analyze/pprof.sh $(APP)

# ---- 検証 -------------------------------------------------------------------
.PHONY: restart-test
restart-test: ## 再起動試験（レギュレーション: 任意タイミングの再起動に耐えること）
	@./tools/bench/restart-test.sh

.PHONY: logs
logs: ## アプリのログを追う
	@ssh $(APP) 'sudo journalctl -f -u $(SERVICE) -n 100'

.PHONY: info
info: ## 現在の設定を表示
	@echo "APP        = $(APP)"
	@echo "APP_HOSTS  = $(APP_HOSTS)"
	@echo "BENCH      = $(BENCH)"
	@echo "TARGET_IP  = $(TARGET_IP)"

.PHONY: dump-images
dump-images: ## posts.imgdata を public/image/ に書き出す（nginx直配信用・冪等）
	@./tools/deploy/dump-images.sh $(APP)

.PHONY: migrate
migrate: ## webapp/sql/migrations/*.sql を適用する（冪等）
	@./tools/deploy/migrate.sh $(APP)

.PHONY: html-save html-check
html-save: ## レスポンスHTMLのスナップショットを取る（テンプレート変更前）
	@./tools/analyze/html-diff.sh save $(APP)

html-check: ## レスポンスHTMLが変わっていないか確認する（テンプレート変更後）
	@./tools/analyze/html-diff.sh check $(APP)
