#!/usr/bin/env bash
# pidstat の出力をプロセス別に平均して降順に並べる。
#
# 「アプリを速くしたのにスコアが動かない」ときは、
# そもそもアプリがマシン全体のCPUの何割を使っているかを見ないと判断できない。
# nginx や mysqld が食っているなら、アプリの最適化はどれだけやっても効かない。
#
# top -bn1 は %CPU の差分が取れず全プロセス0.0%になるので使わない。
#
# usage: ./tools/analyze/cpu-by-process.sh <pidstat-raw.txt>
set -euo pipefail

awk '
  # pidstat -u の行末: ... %CPU CPU Command
  # NF>=10 のガードが要る。空行に $(NF-2) を使うと macOS の awk が
  # "trying to access out of range field" で落ちる。
  NF >= 10 && $NF != "Command" && $(NF-2) ~ /^[0-9.]+$/ {
    cmd = $NF
    cpu[cmd] += $(NF-2)
    n[cmd]++
  }
  END {
    for (c in cpu) printf "%-24s %9.1f %8d\n", c, cpu[c]/n[c], n[c]
  }
' "${1:?usage: cpu-by-process.sh <pidstat-raw.txt>}" | sort -k2 -rn | \
  { printf "%-24s %9s %8s\n" "COMMAND" "AVG_CPU%" "SAMPLES"; cat; }
