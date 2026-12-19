#!/usr/bin/env bash
# 設定の変更（docs/SETTINGS.md）を、ヘッドレス Chrome（仮想認証器）で確かめる。
# 一時ディレクトリを XDG_* にしたゲートウェイとモックヘルパーを別ポートで起動し（常駐のゲートウェイには触れない）、
#   1. 元のポートで パスキー登録 → ログイン → 映像
#   2. y2-remotectl で端末の既定値（低遅延の再生を切、HUD の詳細を開く）を即時に変え、待ち受けのポートを変える（再起動）
#   3. 新しいポートで、登録し直さずにパスキーでログインでき、端末の既定値を使い、確定待ちの帯の「この設定を残す」で確定できる
#   4. 確定がゲートウェイに届き（status に確定待ちがない、最後の結果が client の確定）、資格情報のファイルは RP ID のまま
# を確かめる。
#
# 使い方: ./scripts/test-settings-chrome.sh [制限時間の秒数（既定 120）]   （ポートは既定 18650〜18661。Y2_TEST_SETTINGS_CHROME_PORT）
set -euo pipefail
cd "$(dirname "$0")/.."
secs=${1:-120}
p1=${Y2_TEST_SETTINGS_CHROME_PORT:-18650}
p2=$((p1 + 10))

chrome=$(command -v google-chrome || command -v chromium || command -v chromium-browser || true)
if [[ -z $chrome ]]; then
  echo "Chrome/Chromium が見つかりません" >&2
  exit 1
fi
tmp=$(mktemp -d /tmp/y2-test-settings-chrome.XXXXXX)
bin="$tmp/bin"
mkdir -p "$bin" "$tmp/config"
mkdir -m 700 "$tmp/run"
envs=(XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config" XDG_STATE_HOME="$tmp/state")
pids=()
# shellcheck disable=SC2329 # trap から呼ばれる
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  pkill -KILL -f -- "--user-data-dir=$tmp/chrome/" 2>/dev/null || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
export Y2_SELFTEST_PROFILE_ROOT="$tmp/chrome"
fail() {
  echo "NG: $*" >&2
  tail -n 40 "$tmp/gateway.log" >&2 || true
  exit 1
}

CGO_ENABLED=0 go build -o "$bin/gateway" ./gateway/cmd/gateway
CGO_ENABLED=0 go build -o "$bin/mockhelper" ./mockhelper
CGO_ENABLED=0 go build -o "$bin/selftest-cdp" ./gateway/cmd/selftest-cdp
CGO_ENABLED=0 go build -o "$bin/y2-remotectl" ./gateway/cmd/y2-remotectl

conf="$tmp/config/gateway.conf"
printf 'listen = 127.0.0.1:%d\nice-port = %d\n' "$p1" "$((p1 + 1))" >"$conf"
chmod 600 "$conf"

env "${envs[@]}" "$bin"/mockhelper >"$tmp/mock.log" 2>&1 &
pids+=($!)
env "${envs[@]}" "$bin"/gateway -config "$conf" -web web -settings-trial 90s >"$tmp/gateway.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 50); do
  curl -fsS -o /dev/null -H "Host: localhost:$p1" "http://127.0.0.1:$p1/" 2>/dev/null && break
  sleep 0.2
done
enroll_out=$(env "${envs[@]}" "$bin"/gateway enroll --admin --label selftest-settings)
url=$(grep -o "http://localhost:$p1/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out") || fail "登録用 URL が発行されません"
url=${url/\#token=/#selftest\&video\&token=}
creds_before=$(ls "$tmp/config/y2-remote/credentials/")

ctl="env XDG_RUNTIME_DIR=$tmp/run XDG_CONFIG_HOME=$tmp/config XDG_STATE_HOME=$tmp/state $bin/y2-remotectl"
cmd="$ctl config set client-low-latency=false client-hud-details=true && $ctl config set listen=127.0.0.1:$p2 --yes"
"$bin"/selftest-cdp -chrome "$chrome" -url "$url" -video-only -timeout "${secs}s" \
  -settings-cmd "$cmd" -settings-url "http://localhost:$p2/enroll#selftest&video" -settings-want-defaults "lowlat=0 cursor=1 hud=1" ||
  fail "ブラウザでの確認に失敗しました"

st=$($ctl status --json)
python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d.get("trial") is None, d; assert d["last"]["result"]=="confirmed" and d["last"]["by"]=="client", d["last"]' "$st" ||
  fail "クライアントの確定がゲートウェイに届いていません: $st"
grep -qx "listen = 127.0.0.1:$p2" "$conf" || fail "確定した設定が設定ファイルにありません"
[[ $(ls "$tmp/config/y2-remote/credentials/") == "$creds_before" ]] || fail "資格情報のファイルが変わりました"
grep -q '"by":"client".*"event":"settings_confirm"' "$tmp/state/y2-remote/audit.log" || fail "監査ログにクライアントの確定がありません"
echo "設定の変更のブラウザでの確認: すべて OK（新しいポート $p2 で登録し直さずにログイン、端末の既定値、確定待ちの帯から確定）"
