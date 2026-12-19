#!/usr/bin/env bash
# helper-linux の仮想モニタのモード（-capture virtual）を、seat0 のセッションで確かめる（試験用のウィンドウにだけ入力する）。
#
# **実行の前に、デスクトップの前にいる利用者に「これから仮想モニタの試験をします（一時的に仮想モニタが増えます）」と
# 告知し、了承を得ること。** 画面共有の間だけ仮想モニタ（既定 1280x720）が増え、ポインタをそこへ動かし、
# その上に開いた Chrome の試験用のウィンドウにキーとポインタを注入し、IBus のグローバルエンジンを一時的に切り替える。
# クリップボードは使わない（IBus 方式だけ）。
#
#   0. 試験の前の IBus のグローバルエンジン、クリップボード（SHA-256 と長さ）、モニタの構成を記録する
#   1. helper-linux を -capture virtual で起動し、画面共有を始める（仮想モニタが増える）。ポインタを仮想モニタの中央へ
#   2. Chrome の試験用のウィンドウ（キオスクモード）を開く（ポインタのあるモニタ＝仮想モニタに置かれる）。
#      ウィンドウが仮想モニタの上にあり、フォーカスがあることを確かめてから入力を送る
#   3. 画面共有を止め、仮想モニタが消えたこと、エンジンとクリップボードが試験の前と同じことを確かめる
#
# 使い方: ./scripts/virtualtest-helper-linux.sh [幅x高さ]
# shellcheck disable=SC2034 # *_pid は stop_pid が名前で参照する
set -euo pipefail
cd "$(dirname "$0")/.."
size=${1:-1280x720}
vw=${size%x*}
vh=${size#*x}

chrome=$(command -v google-chrome || command -v chromium || true)
[[ -n $chrome ]] || { echo "Chrome が見つかりません" >&2; exit 1; }
mkdir -p bin
CGO_ENABLED=0 go build -o bin/helper-linux ./helper-linux/cmd/helper-linux
CGO_ENABLED=0 go build -o bin/spike ./helper-linux/cmd/spike

tmp=$(mktemp -d /tmp/y2-virtualtest.XXXXXX)
mkdir -m 700 "$tmp/win" "$tmp/flags"
helper_pid=
spike_pid=
win_pid=
state=${XDG_STATE_HOME:-$HOME/.local/state}/y2-remote/ibus-engine-before
stop_pid() {
  local p=${!1}
  if [[ -n $p ]]; then
    kill "$p" 2>/dev/null || true
    wait "$p" 2>/dev/null || true
    printf -v "$1" '%s' ""
  fi
}
# shellcheck disable=SC2329 # trap から呼ばれる
cleanup() {
  stop_pid spike_pid
  stop_pid helper_pid
  stop_pid win_pid
  rm -rf "$tmp"
}
trap cleanup EXIT
engine() { WAYLAND_DISPLAY=wayland-0 ibus engine 2>/dev/null || echo "（読めません）"; }
status=0
ok() { echo "✔ $1"; }
ng() {
  echo "✘ $1" >&2
  status=1
}

echo "=== 0. 試験の前の状態"
engine_before=$(engine)
clip_before=$(./bin/spike clipread)
mon_before=$(./bin/spike monitors)
echo "IBus のグローバルエンジン: $engine_before"
echo "$clip_before"
echo "モニタ: $mon_before"

echo "=== 1. helper-linux（-capture virtual -virtual-size $size）"
./bin/helper-linux -config none -socket "$tmp/h.sock" -capture virtual -virtual-size "$size" -debug >"$tmp/helper.log" 2>&1 &
helper_pid=$!
sleep 1.5
./bin/spike virtualtest -socket "$tmp/h.sock" -win-dir "$tmp/win" -flag-dir "$tmp/flags" -width "$vw" -height "$vh" &
spike_pid=$!
while [[ ! -e $tmp/flags/ready ]]; do
  if ! kill -0 "$spike_pid" 2>/dev/null; then
    wait "$spike_pid" || true
    spike_pid=
    echo "仮想モニタの確認の段階で中止しました（入力は送っていません）" >&2
    grep -E "WARN|ERROR|仮想|画面共有" "$tmp/helper.log" | cut -c1-220 >&2 || true
    exit 1
  fi
  sleep 0.2
done

echo "=== 2. Chrome の試験用のウィンドウ（仮想モニタの上）"
./bin/spike testwin -dir "$tmp/win" -chrome "$chrome" &
win_pid=$!
for _ in $(seq 1 40); do
  ./bin/spike testwin-focus -dir "$tmp/win" >/dev/null 2>&1 && break
  sleep 0.5
done
./bin/spike testwin-focus -dir "$tmp/win" >/dev/null 2>&1 || { echo "試験用のウィンドウにフォーカスがありません。入力は送らずに中止します" >&2; exit 1; }
echo "  フォーカスあり"
touch "$tmp/flags/next"
wait "$spike_pid" || status=$?
spike_pid=
echo "--- Chrome の試験用のウィンドウの記録"
./bin/spike testwin-log -dir "$tmp/win" || true

echo "=== 3. 終了と、試験の後の状態"
kill -TERM "$helper_pid"
wait "$helper_pid" || true
helper_pid=
stop_pid win_pid
sleep 1
echo "--- helper-linux のログ（抜粋）"
grep -E "画面共有の|仮想|IBus|確定文字列|解放|キーフレーム|映像のパラメータ|WARN|ERROR|終了" "$tmp/helper.log" | sed -E 's/^time=[^ ]+T([0-9:.]+)\+09:00/\1/' | cut -c1-220 || true
mon_after=$(./bin/spike monitors)
engine_after=$(engine)
clip_after=$(./bin/spike clipread)
echo "モニタ: $mon_after（試験の前: $mon_before）"
echo "IBus のグローバルエンジン: $engine_after（試験の前: $engine_before）"
echo "$clip_after"
if [[ $mon_after == "$mon_before" ]]; then ok "仮想モニタは消え、モニタの構成は試験の前と同じ"; else ng "モニタの構成が試験の前と違う"; fi
if [[ $engine_after == "$engine_before" ]]; then ok "IBus のグローバルエンジンは元に戻った"; else ng "IBus のグローバルエンジンが元に戻っていない"; fi
if [[ ! -e $state ]]; then ok "切り替え前のエンジンの記録ファイルは残っていない"; else ng "記録ファイルが残っている: $state"; fi
if [[ $clip_after == "$clip_before" ]]; then ok "クリップボードの内容は変わっていない"; else ng "クリップボードの内容が変わった"; fi
exit "$status"
