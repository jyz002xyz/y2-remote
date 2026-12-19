#!/usr/bin/env bash
# IBus の接続を保つ方式（2026-12-15 決定）と、確定文字列の入れ方の切り替えを、実際のデスクトップで確かめる
# （試験用のウィンドウにだけ入力する）。
#
# **実行の前に、デスクトップの前にいる利用者の了承を得ること。** 実際のデスクトップにキーとポインタを注入し、
# IBus のグローバルエンジンを一時的に切り替える。**クリップボード方式の段階で、クリップボードの内容を
# 試験の文字列で上書きする**（元の内容には戻せない）。
#
# 1 回の helper-linux の起動中に、1 本の IPC 接続で画面共有の開始と終了を 2 回くり返す。
#   0. 試験の前の IBus のグローバルエンジン、入力ソース（gsettings）、クリップボード（SHA-256 と長さ）を記録する
#   1. 端末の試験用のウィンドウ（Ptyxis の別インスタンスで、シェルを起動せず、受け取ったバイト列を表示するだけ）に、
#      IBus 方式の確定文字列（絵文字を含む）とキー。終了後にエンジンが元に戻ること、クリップボードが変わらないこと
#   2. Chrome の試験用のウィンドウ（キオスクモード）に、IBus 方式 → クリップボード方式 → IBus 方式の確定文字列。
#      終了後にエンジンが元に戻ること
#   3. helper-linux を終了し（登録した接続を閉じる）、エンジンが元のままであること、記録ファイルが残らないこと、
#      クリップボードがクリップボード方式で送った文字列だけになっていること
#
# 使い方: ./scripts/keeptest-helper-linux.sh
# shellcheck disable=SC2034 # *_pid は stop_pid が名前で参照する
set -euo pipefail
cd "$(dirname "$0")/.."

chrome=$(command -v google-chrome || command -v chromium || true)
[[ -n $chrome ]] || { echo "Chrome が見つかりません" >&2; exit 1; }
command -v ptyxis >/dev/null || { echo "Ptyxis が見つかりません" >&2; exit 1; }

mkdir -p bin
CGO_ENABLED=0 go build -o bin/helper-linux ./helper-linux/cmd/helper-linux
CGO_ENABLED=0 go build -o bin/spike ./helper-linux/cmd/spike

tmp=$(mktemp -d /tmp/y2-keeptest.XXXXXX)
mkdir -m 700 "$tmp/win" "$tmp/term" "$tmp/flags"
win=$tmp/win
term=$tmp/term
clip_text="クリップボード方式"
helper_pid=
spike_pid=
sampler_pid=
win_pid=
term_pid=
state=${XDG_STATE_HOME:-$HOME/.local/state}/y2-remote/ibus-engine-before
# shellcheck disable=SC2329 # trap から呼ばれる
stop_pid() { # $1: 変数名
  local p=${!1}
  if [[ -n $p ]]; then
    kill "$p" 2>/dev/null || true
    wait "$p" 2>/dev/null || true
    printf -v "$1" '%s' ""
  fi
}
# shellcheck disable=SC2329
cleanup() {
  stop_pid spike_pid
  stop_pid helper_pid
  stop_pid sampler_pid
  stop_pid win_pid
  stop_pid term_pid
  rm -rf "$tmp"
}
trap cleanup EXIT

engine() { WAYLAND_DISPLAY=wayland-0 ibus engine 2>/dev/null || echo "（読めません）"; }
listed() { WAYLAND_DISPLAY=wayland-0 ibus list-engine 2>/dev/null | grep -c 'y2-remote-commit' || true; }
wait_focus() { # $1: testwin-focus / termwin-focus、$2: ディレクトリ
  local _
  for _ in $(seq 1 40); do
    if ./bin/spike "$1" -dir "$2" >/dev/null 2>&1; then return 0; fi
    sleep 0.5
  done
  return 1
}
sampler() {
  local prev="" cur
  while :; do
    cur="mru=$(gsettings get org.gnome.desktop.input-sources mru-sources | tr -d ' ') ibus=$(engine)"
    if [[ $cur != "$prev" ]]; then
      echo "$(date +%T.%3N) $cur" >>"$tmp/sampler.log"
      prev=$cur
    fi
    sleep 0.2
  done
}
status=0
ok() { echo "✔ $1"; }
ng() {
  echo "✘ $1" >&2
  status=1
}

echo "=== 0. 試験の前の状態"
engine_before=$(engine)
echo "gsettings sources: $(gsettings get org.gnome.desktop.input-sources sources)"
echo "gsettings mru-sources: $(gsettings get org.gnome.desktop.input-sources mru-sources)"
echo "IBus のグローバルエンジン: $engine_before"
echo "エンジンの一覧の y2-remote-commit: $(listed) 件"
clip_before=$(./bin/spike clipread)
echo "$clip_before"
[[ ! -e $state ]] || echo "記録ファイル $state が既にあります（helper-linux が起動時に戻します）"
sampler &
sampler_pid=$!

echo "=== 1. 端末の試験用のウィンドウを開き、helper-linux を起動する"
./bin/spike termwin -dir "$term" &
term_pid=$!
echo "--- 端末の試験用のウィンドウのフォーカスを待ちます（最大 20 秒）"
wait_focus termwin-focus "$term" || { echo "端末の試験用のウィンドウにフォーカスがありません。入力は送らずに中止します" >&2; exit 1; }
echo "  フォーカスあり"
./bin/helper-linux -config none -socket "$tmp/h.sock" -debug >"$tmp/helper.log" 2>&1 &
helper_pid=$!
sleep 1.5
# RegisterComponent で登録したエンジンは ibus list-engine には出ない（2026-12-15 の実測）。情報として表示するだけ
echo "エンジンの一覧の y2-remote-commit（起動後、画面共有の前）: $(listed) 件"
echo "gsettings sources（起動後）: $(gsettings get org.gnome.desktop.input-sources sources)"
./bin/spike keeptest -socket "$tmp/h.sock" -term-dir "$term" -win-dir "$win" -flag-dir "$tmp/flags" -clip-text "$clip_text" &
spike_pid=$!
while [[ ! -e $tmp/flags/cycle1.done ]]; do
  if ! kill -0 "$spike_pid" 2>/dev/null; then
    wait "$spike_pid" || status=$?
    spike_pid=
    echo "1 回目を中止しました" >&2
    exit 1
  fi
  sleep 0.2
done
echo "--- 端末の試験用のウィンドウの記録"
./bin/spike termwin-log -dir "$term"
stop_pid term_pid
e=$(engine)
if [[ $e == "$engine_before" ]]; then ok "1 回目の終了後、エンジンは元（$e）"; else ng "1 回目の終了後のエンジンが $e（元は $engine_before）"; fi
clip_mid=$(./bin/spike clipread)
echo "$clip_mid"
if [[ $clip_mid == "$clip_before" ]]; then ok "1 回目（IBus 方式）の後、クリップボードは変わっていない"; else ng "1 回目の後にクリップボードが変わった"; fi

echo "=== 2. Chrome の試験用のウィンドウ"
./bin/spike testwin -dir "$win" -chrome "$chrome" &
win_pid=$!
echo "--- Chrome の試験用のウィンドウのフォーカスを待ちます（最大 20 秒）"
wait_focus testwin-focus "$win" || { echo "試験用のウィンドウにフォーカスがありません。入力は送らずに中止します" >&2; exit 1; }
echo "  フォーカスあり"
touch "$tmp/flags/next"
wait "$spike_pid" || status=$?
spike_pid=
echo "--- Chrome の試験用のウィンドウの記録"
./bin/spike testwin-log -dir "$win"
e=$(engine)
if [[ $e == "$engine_before" ]]; then ok "2 回目の終了後、エンジンは元（$e）"; else ng "2 回目の終了後のエンジンが $e（元は $engine_before）"; fi

echo "=== 3. helper-linux を終了する（登録した接続を閉じる）"
kill -TERM "$helper_pid"
wait "$helper_pid" || true
helper_pid=
sleep 1.5
stop_pid win_pid
stop_pid sampler_pid
echo "--- helper-linux のログ（抜粋）"
grep -E "IBus|確定文字列|解放|画面共有の|注入に失敗|WARN|ERROR|終了" "$tmp/helper.log" | sed -E 's/^time=[^ ]+T([0-9:.]+)\+09:00/\1/' | cut -c1-220 || true
echo "--- 試験の間の入力ソースと IBus のエンジンの記録（変化したときだけ）"
cat "$tmp/sampler.log"
echo "gsettings sources: $(gsettings get org.gnome.desktop.input-sources sources)"
echo "gsettings mru-sources: $(gsettings get org.gnome.desktop.input-sources mru-sources)"
engine_after=$(engine)
echo "IBus のグローバルエンジン: $engine_after（試験の前: $engine_before）"
if [[ $engine_after == "$engine_before" ]]; then ok "helper-linux の終了後も、エンジンは元のまま"; else ng "終了後のエンジンが元に戻っていない"; fi
if [[ ! -e $state ]]; then ok "切り替え前のエンジンの記録ファイルは残っていない"; else ng "記録ファイルが残っている: $state"; fi
echo "エンジンの一覧の y2-remote-commit（終了後）: $(listed) 件"
clip_after=$(./bin/spike clipread)
echo "$clip_after"
want="クリップボード: sha256=$(printf '%s' "$clip_text" | sha256sum | cut -d' ' -f1) 長さ=$(printf '%s' "$clip_text" | wc -c) バイト"
if [[ $clip_after == "$want" ]]; then
  ok "クリップボードは、クリップボード方式で送った「$clip_text」だけで上書きされた（IBus 方式の文字列は入っていない）"
else
  ng "クリップボードがクリップボード方式で送った文字列と一致しない（期待: $want）"
fi
exit "$status"
