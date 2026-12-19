#!/usr/bin/env bash
# helper-linux（実際の GNOME のデスクトップ）とゲートウェイをつなぎ、ヘッドレス Chrome で
# 「登録 → ログイン → 映像の受信」までを確かめる。**入力は一切送らない**（#selftest-video）。
#
# - ヘッドレス Chrome なので、受け取った映像は画面に出ない（同じマシンで表示したときの映り込みは起きない）
# - ゲートウェイの資格情報・監査ログ・ソケットは一時ディレクトリ（XDG_* を差し替え）に置き、本物には触れない
# - helper-linux は本物のセッションバスと PipeWire を使う（このユーザーの GNOME のデスクトップを共有する。
#   クライアントの接続中だけ、上部バーに画面共有の表示が出る）。ソケットだけ一時ディレクトリに置く
# - helper-linux は -text-method clipboard で動かす（IBus のグローバルエンジンを切り替えないため。入力は送らないので
#   クリップボードにも触れない）
# - 確かめること：映像の受信とエンコーダの表示、SPS から決めた profile-level-id、クライアントの切断で
#   画面共有が止まること（capture_stop）
# - 別ポート（既定 18463/18464）で待ち受け、終わったら片付ける
#
# 使い方: ./scripts/selftest-helper-linux.sh [制限時間の秒数（既定 40）]
#   Y2_HELPER_ARGS で helper-linux に追加の引数を渡せる（例 Y2_HELPER_ARGS="-encoder x264"）
#   Y2_SELFTEST_CAPTURE=1 で y2-capture（capture/）も作り、helper と同じディレクトリに置く（カーソルをメタデータで受ける経路）。
#   既定では置かない（helper は y2-capture を見つけられず、映像に描き込む方式に戻ることを確かめる）
#   Y2_SELFTEST_CAPTURE=fake で、--check だけ通り起動に失敗する偽の y2-capture を置く（セッションの途中で使えなくなったとき、
#   接続を閉じて映像に描き込む方式のセッションを作り直すことを確かめる）
#   Y2_SELFTEST_IDLE=1 で、ゲートウェイの無操作の切断を短く（-idle-timeout 10s、-idle-warn 4s）して、予告と切断の後に
#   helper が画面共有を止める（capture_stop。上部バーの表示が消える）ことを確かめる。入力は一切送らない（2026-12-19）
# 実行ファイルは一時ディレクトリに作る（リポジトリの bin/ は常駐のユニットが使うので、置き換えない。2026-12-15 から）
set -euo pipefail
cd "$(dirname "$0")/.."
secs=${1:-40}
port=${Y2_SELFTEST_PORT:-18463}
ice_port=$((port + 1))

chrome=$(command -v google-chrome || command -v chromium || command -v chromium-browser || true)
if [[ -z $chrome ]]; then
  echo "Chrome/Chromium が見つかりません" >&2
  exit 1
fi

tmp=$(mktemp -d /tmp/y2-selftest-hl.XXXXXX)
mkdir -m 700 "$tmp/run" "$tmp/run/y2-remote" "$tmp/bin"
bin=$tmp/bin
CGO_ENABLED=0 go build -o "$bin/gateway" ./gateway/cmd/gateway
CGO_ENABLED=0 go build -o "$bin/helper-linux" ./helper-linux/cmd/helper-linux
CGO_ENABLED=0 go build -o "$bin/selftest-cdp" ./gateway/cmd/selftest-cdp
if [[ ${Y2_SELFTEST_CAPTURE:-} == 1 ]]; then
  command make -s -C capture out/y2-capture
  cp capture/out/y2-capture "$bin/y2-capture"
elif [[ ${Y2_SELFTEST_CAPTURE:-} == fake ]]; then
  cat >"$bin/y2-capture" <<'FAKE'
#!/bin/bash
[ "$1" = --check ] && exit 0
echo "偽の y2-capture：起動に失敗" >&2
exit 1
FAKE
  chmod +x "$bin/y2-capture"
fi
envs=(XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config" XDG_STATE_HOME="$tmp/state")
pids=()
# shellcheck disable=SC2329 # trap から呼ばれる
cleanup() {
  # 起動の逆（ゲートウェイ → ヘルパー）の順に止める
  local i
  for ((i = ${#pids[@]} - 1; i >= 0; i--)); do
    kill "${pids[i]}" 2>/dev/null || true
    wait "${pids[i]}" 2>/dev/null || true
  done
  # selftest-cdp が強制終了されたときなどに残った Chrome（このスクリプトのプロファイルを使うものだけ）を止めてから消す
  pkill -KILL -f -- "--user-data-dir=$tmp/chrome/" 2>/dev/null || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT # Ctrl+C・TERM でも EXIT の trap（後始末）を通る
trap 'exit 143' TERM
# ヘッドレス Chrome の一時プロファイルは、この一時ディレクトリの中にまとめる（selftest-cdp が回ごとに消し、残っても上で消える）
export Y2_SELFTEST_PROFILE_ROOT="$tmp/chrome"

# shellcheck disable=SC2086 # 空白で区切った追加の引数を、そのまま渡す
"$bin/helper-linux" -config none -socket "$tmp/run/y2-remote/helper.sock" -text-method clipboard ${Y2_HELPER_ARGS:-} >"$tmp/helper.log" 2>&1 &
pids+=($!)
gw_extra=()
if [[ ${Y2_SELFTEST_IDLE:-} == 1 ]]; then
  gw_extra=(-idle-timeout 10s -idle-warn 4s)
fi
env "${envs[@]}" "$bin/gateway" -config none -web web -listen "127.0.0.1:$port" -ice-port "$ice_port" "${gw_extra[@]}" >"$tmp/gateway.log" 2>&1 &
pids+=($!)

for _ in $(seq 1 50); do
  curl -fsS -o /dev/null -H "Host: localhost:$port" "http://127.0.0.1:$port/" 2>/dev/null && break
  sleep 0.2
done

enroll_out=$(env "${envs[@]}" "$bin/gateway" enroll --admin --label selftest)
url=$(grep -o "http://localhost:$port/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out")
url=${url/\#token=/#selftest\&video\&token=}

status=0
# y2-capture の経路では、「ホストのカーソルを手元で描く」の切り替え（接続を切らない往復）も確かめる（入力は送らない）
cdp_extra=()
if [[ ${Y2_SELFTEST_CAPTURE:-} == 1 ]]; then
  cdp_extra=(-cursor-toggle)
fi
if [[ ${Y2_SELFTEST_IDLE:-} == 1 ]]; then
  cdp_extra+=(-idle -idle-no-input)
fi
"$bin/selftest-cdp" -chrome "$chrome" -url "$url" -video-only "${cdp_extra[@]}" \
  -want-video-info '^[0-9]+×[0-9]+@[0-9]+ (vah264enc|vah264lpenc|x264enc)$' -timeout "${secs}s" || status=$?

cdp_end=$(date +%s.%N)

if [[ ${Y2_SELFTEST_IDLE:-} == 1 ]]; then
  # 無操作の切断：ゲートウェイが切り、Chrome がまだ開いている間に（selftest-cdp は切断の後 4 秒待つ）helper が画面共有を止めたこと
  python3 - "$tmp/gateway.log" "$tmp/helper.log" "$cdp_end" <<'PY' || status=1
import re, sys
from datetime import datetime
def first(path, pat):
    for l in open(path):
        if pat in l:
            m = re.search(r"time=(\S+)", l)
            return datetime.fromisoformat(m.group(1)).timestamp() if m else None
    return None
idle = first(sys.argv[1], "msg=無操作のため切断します")
stop = first(sys.argv[2], "画面共有のセッションを止めました")
end = float(sys.argv[3])
if idle is None:
    print("✘ ゲートウェイが無操作で切断していません", file=sys.stderr); sys.exit(1)
if stop is None or not (idle <= stop < end):
    print("✘ 無操作の切断の後、Chrome が開いている間に helper が画面共有を止めていません", file=sys.stderr); sys.exit(1)
print("✔ 無操作の切断から %.2f 秒で、helper が画面共有を止めた（Chrome はまだ開いていた。上部バーの表示が消える）" % (stop - idle))
PY
fi

# クライアントの切断の後、ゲートウェイが動いたまま画面共有が止まること
stopped=0
for _ in $(seq 1 30); do
  if grep -q "画面共有のセッションを止めました" "$tmp/helper.log"; then stopped=1; break; fi
  sleep 0.2
done
echo "--- helper-linux のログ（抜粋）"
grep -E "画面共有|映像のパラメータ|エンコーダを起動|ゲートウェイが|解放|y2-capture|カーソル|WARN|ERROR" "$tmp/helper.log" | cut -c1-220 || true
echo "--- ゲートウェイのログ（抜粋）"
grep -E "ヘルパーに接続|画面の取得|profile-level-id|ヘルパーの映像パラメータ|WebRTC 接続状態|セッションの統計|無操作|クライアント切断|ERROR" "$tmp/gateway.log" | cut -c1-220 || true
if ((stopped == 1)); then
  echo "✔ クライアントの切断で画面共有が止まった（ゲートウェイは動作中）"
else
  echo "✘ クライアントの切断の後も画面共有が止まらない" >&2
  status=1
fi
if grep -q "取り決めに使う profile-level-id.*level=4.0\|取り決めに使う profile-level-id.*level=3.1" "$tmp/gateway.log" && ! grep -q "既定の profile-level-id で取り決めます" "$tmp/gateway.log"; then
  echo "✔ SPS から決めた profile-level-id で取り決めた"
else
  echo "✘ SPS から profile-level-id を決められなかった" >&2
  status=1
fi
if [[ ${Y2_SELFTEST_CAPTURE:-} == 1 ]]; then
  if grep -q "cursor_metadata=true" "$tmp/helper.log" && grep -q "エンコーダを起動しました.*capture=true" "$tmp/helper.log"; then
    echo "✔ y2-capture でカーソルをメタデータで受ける経路で動いた"
  else
    echo "✘ y2-capture の経路で動かなかった" >&2
    status=1
  fi
elif [[ ${Y2_SELFTEST_CAPTURE:-} == fake ]]; then
  if grep -q "映像に描き込む方式に戻します" "$tmp/helper.log" && grep -q "cursor_metadata=false" "$tmp/helper.log" &&
    ! grep -q "以後は x264enc を使います" "$tmp/helper.log"; then
    echo "✔ y2-capture が使えなくなったので、映像に描き込む方式のセッションに作り直した（VA-API は使い続けた）"
  else
    echo "✘ y2-capture が使えなくなったときに、映像に描き込む方式に戻らなかった" >&2
    status=1
  fi
elif grep -q "cursor_metadata=false" "$tmp/helper.log" && grep -q "y2-capture がありません" "$tmp/helper.log"; then
  echo "✔ y2-capture がないので、映像に描き込む方式で動いた"
else
  echo "✘ y2-capture がないときの方式が違う" >&2
  status=1
fi
if grep -q 'msg="入力の注入' "$tmp/helper.log"; then
  echo "✘ ヘルパーが入力を受け取りました（このテストでは入力を送らないはず）" >&2
  status=1
fi
exit "$status"
