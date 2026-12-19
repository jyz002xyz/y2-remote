#!/usr/bin/env bash
# セルフテストのヘッドレス Chrome の一時プロファイルが、終わり方にかかわらず残らないことを確かめる（2026-12-19）。
#
# selftest-cdp を直接動かす（ゲートウェイには接続しない。開けない URL を開かせる）：
#   1. 時間切れ  2. 失敗（Chrome の本体が途中で落ちる）  3. SIGINT（Ctrl+C）  4. SIGTERM
#   5. selftest-cdp の強制終了（SIGKILL）：Chrome の本体は道連れで止まる。残った子プロセスとプロファイルは、
#      呼び出し側（scripts/selftest-*.sh）の trap が片付ける。ここでは同じ片付けをして、片付くことを確かめる
# scripts/selftest-chrome.sh を動かす：
#   6. 途中で Ctrl+C（プロセスグループに SIGINT）  7. 途中で selftest-cdp を SIGKILL（スクリプトは失敗で終わる）
# どの場合も、プロファイルの置き場所が空（または無い）で、そのプロファイルを使う Chrome のプロセスが無いこと。
# 6・7 は、スクリプトの一時ディレクトリ（ゲートウェイ・モックヘルパーを含む）が消えていることも確かめる。
#
# 使い方: ./scripts/test-selftest-cleanup.sh
# shellcheck disable=SC2015 # ok は常に成功するので、A && ok || ng は if と同じ
set -euo pipefail
cd "$(dirname "$0")/.."
chrome=$(command -v google-chrome || command -v chromium || command -v chromium-browser || true)
[[ -n $chrome ]] || { echo "Chrome/Chromium が見つかりません" >&2; exit 1; }

work=$(mktemp -d /tmp/y2-cleanuptest.XXXXXX)
trap 'pkill -KILL -f -- "--user-data-dir=$work/" 2>/dev/null || true; rm -rf "$work"' EXIT
CGO_ENABLED=0 go build -o "$work/selftest-cdp" ./gateway/cmd/selftest-cdp
status=0
ok() { echo "  ✔ $1"; }
ng() {
  echo "  ✘ $1" >&2
  status=1
}

# 置き場所 $1 が空（または無い）で、その下のプロファイルを使う Chrome が無いこと
check_clean() {
  local root=$1 name=$2 n procs
  for _ in $(seq 1 30); do
    procs=$(pgrep -f -- "--user-data-dir=$root/" || true)
    [[ -z $procs ]] && break
    sleep 0.2
  done
  n=$({ find "$root" -mindepth 1 2>/dev/null || true; } | wc -l)
  if [[ -n $procs ]]; then
    ng "$name：Chrome のプロセスが残っています（$(wc -w <<<"$procs") 個）"
  elif ((n > 0)); then
    ng "$name：一時プロファイルが残っています（$(find "$root" -mindepth 1 -maxdepth 1 | head -3 | tr '\n' ' ')）"
  else
    ok "$name：一時プロファイルも Chrome のプロセスも残っていない"
  fi
}

# プロファイルが作られ、Chrome が動き始めるまで待つ
wait_profile() {
  local root=$1
  for _ in $(seq 1 100); do
    if compgen -G "$root/profile-*/DevToolsActivePort" >/dev/null; then return 0; fi
    sleep 0.1
  done
  return 1
}

unreachable=http://127.0.0.1:9/#selftest

echo "=== 1. 時間切れ"
root=$work/r1
Y2_SELFTEST_PROFILE_ROOT=$root "$work/selftest-cdp" -chrome "$chrome" -url "$unreachable" -timeout 4s >"$work/1.log" 2>&1 && ng "成功するはずがない" || true
grep -q '結果: 失敗' "$work/1.log" && ok "時間切れで失敗した" || ng "時間切れの失敗になっていません"
check_clean "$root" "時間切れ"

echo "=== 2. 失敗（Chrome の本体が途中で落ちる）"
root=$work/r2
Y2_SELFTEST_PROFILE_ROOT=$root "$work/selftest-cdp" -chrome "$chrome" -url "$unreachable" -timeout 8s >"$work/2.log" 2>&1 &
p=$!
wait_profile "$root" || ng "Chrome が起動しません"
main=$(pgrep -o -f -- "--user-data-dir=$root/" || true)
[[ -n $main ]] && kill -KILL "$main"
wait "$p" && ng "成功するはずがない" || true
ok "Chrome の本体を止めた後、selftest-cdp が失敗で終わった"
check_clean "$root" "失敗"

for sig in INT TERM; do
  echo "=== $([[ $sig == INT ]] && echo 3 || echo 4). SIG$sig"
  root=$work/r-$sig
  Y2_SELFTEST_PROFILE_ROOT=$root "$work/selftest-cdp" -chrome "$chrome" -url "$unreachable" -timeout 30s >"$work/$sig.log" 2>&1 &
  p=$!
  wait_profile "$root" || ng "Chrome が起動しません"
  t0=$(date +%s.%N)
  kill -"$sig" "$p"
  wait "$p" && ng "成功するはずがない" || true
  awk -v a="$t0" -v b="$(date +%s.%N)" -v s="$sig" 'BEGIN { printf "  SIG%s から終了まで %.1f 秒\n", s, b - a }'
  check_clean "$root" "SIG$sig"
done

echo "=== 5. selftest-cdp の強制終了（SIGKILL）"
root=$work/r5
Y2_SELFTEST_PROFILE_ROOT=$root "$work/selftest-cdp" -chrome "$chrome" -url "$unreachable" -timeout 30s >"$work/5.log" 2>&1 &
p=$!
wait_profile "$root" || ng "Chrome が起動しません"
kill -KILL "$p"
wait "$p" 2>/dev/null || true
sleep 0.5
left=$({ find "$root" -mindepth 1 -maxdepth 1 2>/dev/null || true; } | wc -l)
echo "  強制終了の直後：プロファイル $left 個（selftest-cdp は片付けられない。呼び出し側の trap が片付ける）"
# scripts/selftest-*.sh の trap と同じ片付け
pkill -KILL -f -- "--user-data-dir=$root/" 2>/dev/null || true
rm -rf "$root"
check_clean "$root" "SIGKILL（呼び出し側の片付けの後）"

# scripts/selftest-chrome.sh：スクリプトの一時ディレクトリ（/tmp/y2-selftest.XXXXXX）の中にプロファイルを置く
newest_tmp() { find /tmp -maxdepth 1 -name 'y2-selftest.*' -newer "$work/selftest-cdp" -type d 2>/dev/null; }
run_script_and() {
  local what=$1
  # 別のポートで動かす（ほかのセルフテストや常駐のゲートウェイと重ならないように）
  setsid env Y2_SELFTEST_PORT=18543 Y2_SELFTEST_TLS_PORT=18553 Y2_SELFTEST_IDLE_PORT=18563 \
    ./scripts/selftest-chrome.sh 60 >"$work/script-$what.log" 2>&1 &
  local sp=$! d=""
  for _ in $(seq 1 600); do
    d=$(newest_tmp | head -1)
    if [[ -n $d ]] && compgen -G "$d/chrome/profile-*/DevToolsActivePort" >/dev/null; then break; fi
    sleep 0.1
  done
  [[ -n $d ]] || { ng "$what：スクリプトの一時ディレクトリが見つかりません"; return; }
  sleep 2
  if [[ $what == ctrl-c ]]; then
    kill -INT -- -"$sp" # 端末の Ctrl+C と同じく、プロセスグループ全体に送る
  else
    kill -KILL "$(pgrep -f -- "$d/bin/selftest-cdp -chrome" | head -1)"
  fi
  wait "$sp" && ng "$what：成功するはずがない" || true
  for _ in $(seq 1 50); do [[ -d $d ]] || break; sleep 0.2; done
  if [[ -d $d ]]; then
    ng "$what：スクリプトの一時ディレクトリが残っています（$d）"
  else
    ok "$what：スクリプトの一時ディレクトリ（プロファイル・ゲートウェイの状態を含む）が消えた"
  fi
  check_clean "$d/chrome" "$what"
  if pgrep -f -- "$d/bin/" >/dev/null; then
    ng "$what：スクリプトのゲートウェイ・モックヘルパーが残っています"
  else
    ok "$what：スクリプトのゲートウェイ・モックヘルパーも残っていない"
  fi
}
echo "=== 6. selftest-chrome.sh の途中で Ctrl+C"
run_script_and ctrl-c
echo "=== 7. selftest-chrome.sh の途中で selftest-cdp を SIGKILL"
run_script_and kill-cdp

if pgrep -f -- '--user-data-dir=/tmp/y2-selftest-chrome-' >/dev/null || compgen -G '/tmp/y2-selftest-chrome-*' >/dev/null; then
  ng "古い置き場所（/tmp/y2-selftest-chrome-*）にプロファイルかプロセスがあります"
fi
((status == 0)) && echo "結果: 成功" || echo "結果: 失敗"
exit "$status"
