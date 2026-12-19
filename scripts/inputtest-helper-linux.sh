#!/usr/bin/env bash
# helper-linux の入力の注入と、IBus のエンジンによる確定文字列の入力を、実際のデスクトップで確かめる
# （試験用のウィンドウにだけ入力する）。
#
# **実行の前に、デスクトップの前にいる利用者の了承を得ること。** 実際のデスクトップにキーとポインタを注入し、
# IBus のグローバルエンジンを一時的に切り替える。
#
# 0. 試験の前の IBus のグローバルエンジンと、クリップボードの内容（SHA-256 と長さ）を記録する
# 1. Chrome の試験用のウィンドウ（キオスクモード＝全画面。受け取ったイベントを記録・表示する）
#    A：helper-linux へ IPC で直接、決まった入力を送る（グループごとにフォーカスを確かめ、外れたら中止）
#       確定文字列が Chrome に届かなければ、Chrome に --enable-wayland-ime を付けて A をもう一度行う
#    B：ゲートウェイとつなぎ、ヘッドレス Chrome のクライアントの自己テスト（#selftest）の入力を送る
# 2. 端末の試験用のウィンドウ（Ptyxis の別インスタンスで、シェルを起動せずに、受け取ったバイト列を表示するだけの
#    プログラムを直接実行。Enter を受けても何も実行されない）
#    T：helper-linux へ IPC で直接、キーと確定文字列を送る
# 3. 試験の後の IBus のグローバルエンジンが試験の前と同じこと、記録ファイルが残っていないこと、
#    クリップボードの内容が試験の前と同じことを確かめる
#
# 使い方: ./scripts/inputtest-helper-linux.sh
set -euo pipefail
cd "$(dirname "$0")/.."

chrome=$(command -v google-chrome || command -v chromium || true)
[[ -n $chrome ]] || { echo "Chrome が見つかりません" >&2; exit 1; }
command -v ptyxis >/dev/null || { echo "Ptyxis が見つかりません" >&2; exit 1; }

mkdir -p bin
CGO_ENABLED=0 go build -o bin/gateway ./gateway/cmd/gateway
CGO_ENABLED=0 go build -o bin/helper-linux ./helper-linux/cmd/helper-linux
CGO_ENABLED=0 go build -o bin/selftest-cdp ./gateway/cmd/selftest-cdp
CGO_ENABLED=0 go build -o bin/spike ./helper-linux/cmd/spike

tmp=$(mktemp -d /tmp/y2-inputtest.XXXXXX)
mkdir -m 700 "$tmp/run" "$tmp/run/y2-remote" "$tmp/win" "$tmp/term"
win=$tmp/win
term=$tmp/term
pids=()
win_pid=
term_pid=
state=${XDG_STATE_HOME:-$HOME/.local/state}/y2-remote/ibus-engine-before
# shellcheck disable=SC2329 # trap から呼ばれる
stop_pids() {
  local i
  for ((i = ${#pids[@]} - 1; i >= 0; i--)); do
    kill "${pids[i]}" 2>/dev/null || true
    wait "${pids[i]}" 2>/dev/null || true
  done
  pids=()
}
# shellcheck disable=SC2329
close_win() {
  if [[ -n $win_pid ]]; then
    kill "$win_pid" 2>/dev/null || true
    wait "$win_pid" 2>/dev/null || true
    win_pid=
  fi
}
# shellcheck disable=SC2329
close_term() {
  if [[ -n $term_pid ]]; then
    kill "$term_pid" 2>/dev/null || true
    wait "$term_pid" 2>/dev/null || true
    term_pid=
  fi
}
# shellcheck disable=SC2329
cleanup() {
  [[ -z ${pids_sampler:-} ]] || kill "$pids_sampler" 2>/dev/null || true
  stop_pids
  close_win
  close_term
  rm -rf "$tmp"
}
trap cleanup EXIT

engine() { WAYLAND_DISPLAY=wayland-0 ibus engine 2>/dev/null || echo "（読めません）"; }
helper_log() {
  grep -E "IBus|確定文字列|解放|画面共有の|注入に失敗|WARN|ERROR" "$1" | sed -E 's/^time=[^ ]+T([0-9:.]+)\+09:00/\1/' | cut -c1-220 || true
}
wait_focus() { # $1: testwin-focus / termwin-focus、$2: ディレクトリ
  local _
  for _ in $(seq 1 40); do
    if ./bin/spike "$1" -dir "$2" >/dev/null 2>&1; then return 0; fi
    sleep 0.5
  done
  return 1
}

# 試験の間、gnome-shell が把握する入力ソース（gsettings の sources / mru-sources / current）と、IBus の実際の
# グローバルエンジンを 0.2 秒ごとに記録する（読み取りのみ）。変わったときだけ書く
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
echo "=== 0. 試験の前の状態"
engine_before=$(engine)
echo "gsettings sources: $(gsettings get org.gnome.desktop.input-sources sources)"
echo "gsettings mru-sources: $(gsettings get org.gnome.desktop.input-sources mru-sources)"
echo "gsettings current（旧い鍵）: $(gsettings get org.gnome.desktop.input-sources current 2>/dev/null || echo なし)"
sampler &
pids_sampler=$!
clip_before=$(./bin/spike clipread)
echo "IBus のグローバルエンジン: $engine_before"
echo "$clip_before"
if [[ -e $state ]]; then
  echo "記録ファイル $state が既にあります（helper-linux が起動時に戻します）"
fi
status=0

stage_a() { # $1: ラベル
  ./bin/helper-linux -config none -socket "$tmp/a.sock" -debug >"$tmp/helper-a.log" 2>&1 &
  pids+=($!)
  sleep 1
  ./bin/spike inject -socket "$tmp/a.sock" -dir "$win" -mode chrome || status=$?
  sleep 1.5
  stop_pids
  echo "--- helper-linux（$1）のログ（抜粋）"
  helper_log "$tmp/helper-a.log"
  echo "IBus のグローバルエンジン（$1 の後）: $(engine)"
}

open_win() { # $1: 追加の引数
  # shellcheck disable=SC2086
  ./bin/spike testwin -dir "$win" -chrome "$chrome" $1 &
  win_pid=$!
  echo "--- Chrome の試験用のウィンドウのフォーカスを待ちます（最大 20 秒。出ない場合はウィンドウをクリックしてください）"
  if ! wait_focus testwin-focus "$win"; then
    echo "試験用のウィンドウにフォーカスがありません。入力は送らずに中止します" >&2
    exit 1
  fi
  echo "  フォーカスあり"
}

echo "=== 1A. Chrome の試験用のウィンドウ：helper-linux へ IPC で直接送る"
open_win ""
stage_a "1A"
echo "--- 試験用のウィンドウの記録（1A の後）"
./bin/spike testwin-log -dir "$win" | tee "$tmp/win-a.txt"
((status == 0)) || { echo "1A を中止しました" >&2; exit "$status"; }
ime_flag=""
if ! grep -q '^テキスト欄の内容: .*日本語' "$tmp/win-a.txt"; then
  echo "=== 1A'. 確定文字列が Chrome に届かなかったため、--enable-wayland-ime を付けた Chrome でもう一度"
  close_win
  ime_flag="-wayland-ime"
  open_win "$ime_flag"
  stage_a "1A'"
  echo "--- 試験用のウィンドウの記録（1A' の後）"
  ./bin/spike testwin-log -dir "$win"
  ((status == 0)) || { echo "1A' を中止しました" >&2; exit "$status"; }
fi

echo "=== 1B. ゲートウェイ経由（ヘッドレス Chrome のクライアントの自己テストの入力）"
./bin/spike testwin-focus -dir "$win" >/dev/null || { echo "フォーカスが外れたため 1B を中止します" >&2; exit 1; }
port=18473
envs=(XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config")
./bin/helper-linux -config none -socket "$tmp/run/y2-remote/helper.sock" -debug >"$tmp/helper-b.log" 2>&1 &
pids+=($!)
env "${envs[@]}" XDG_STATE_HOME="$tmp/state" ./bin/gateway -config none -web web -listen "127.0.0.1:$port" -ice-port $((port + 1)) -debug >"$tmp/gateway.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 50); do
  curl -fsS -o /dev/null -H "Host: localhost:$port" "http://127.0.0.1:$port/" 2>/dev/null && break
  sleep 0.2
done
url=$(env "${envs[@]}" XDG_STATE_HOME="$tmp/state" ./bin/gateway enroll --admin --label inputtest | grep -o "http://localhost:$port/enroll#token=[A-Za-z0-9_-]*")
url=${url/\#token=/#selftest\&token=}
./bin/selftest-cdp -chrome "$chrome" -url "$url" -video-only -timeout 40s -linger 5s | grep -E "^結果|✘" || status=$?
sleep 1.5
echo "--- helper-linux（1B）のログ（抜粋）"
helper_log "$tmp/helper-b.log"
echo "--- ゲートウェイ（1B）のログ（抜粋）"
grep -E "画面の取得|profile-level-id" "$tmp/gateway.log" | sed -E 's/^time=[^ ]+T([0-9:.]+)\+09:00/\1/' | cut -c1-200 || true
stop_pids
echo "--- 試験用のウィンドウの記録（1B の後）"
./bin/spike testwin-log -dir "$win" | tail -16
echo "IBus のグローバルエンジン（1B の後）: $(engine)"
close_win
((status == 0)) || { echo "1B に失敗しました" >&2; exit "$status"; }

echo "=== 2T. 端末の試験用のウィンドウ（シェルなし）：helper-linux へ IPC で直接送る"
./bin/spike termwin -dir "$term" &
term_pid=$!
echo "--- 端末の試験用のウィンドウのフォーカスを待ちます（最大 20 秒。出ない場合はウィンドウをクリックしてください）"
if ! wait_focus termwin-focus "$term"; then
  echo "端末の試験用のウィンドウにフォーカスがありません。入力は送らずに中止します" >&2
  exit 1
fi
echo "  フォーカスあり"
./bin/helper-linux -config none -socket "$tmp/t.sock" -debug >"$tmp/helper-t.log" 2>&1 &
pids+=($!)
sleep 1
./bin/spike inject -socket "$tmp/t.sock" -dir "$term" -mode term || status=$?
sleep 0.5
stop_pids
echo "--- helper-linux（2T）のログ（抜粋）"
helper_log "$tmp/helper-t.log"
echo "--- 端末の試験用のウィンドウの記録"
./bin/spike termwin-log -dir "$term"
close_term
((status == 0)) || { echo "2T を中止しました" >&2; exit "$status"; }

kill "$pids_sampler" 2>/dev/null || true
echo "=== 3. 試験の後の状態"
echo "gsettings sources: $(gsettings get org.gnome.desktop.input-sources sources)"
echo "gsettings mru-sources: $(gsettings get org.gnome.desktop.input-sources mru-sources)"
echo "--- 試験の間の入力ソースと IBus のエンジンの記録（変化したときだけ）"
cat "$tmp/sampler.log"
engine_after=$(engine)
clip_after=$(./bin/spike clipread)
echo "IBus のグローバルエンジン: $engine_after（試験の前: $engine_before）"
echo "$clip_after"
if [[ $engine_after == "$engine_before" ]]; then echo "✔ IBus のグローバルエンジンは元に戻った"; else echo "✘ IBus のグローバルエンジンが元に戻っていない" >&2; status=1; fi
if [[ ! -e $state ]]; then echo "✔ 切り替え前のエンジンの記録ファイルは残っていない"; else echo "✘ 記録ファイルが残っている: $state" >&2; status=1; fi
if [[ $clip_after == "$clip_before" ]]; then echo "✔ クリップボードの内容は変わっていない"; else echo "✘ クリップボードの内容が変わった" >&2; status=1; fi
[[ -z $ime_flag ]] || echo "注意：Chrome は --enable-wayland-ime を付けたときだけ確定文字列を受け取った"
exit "$status"
