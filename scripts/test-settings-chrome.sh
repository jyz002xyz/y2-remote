#!/usr/bin/env bash
# Checks settings changes (docs/SETTINGS.md) with headless Chrome (virtual authenticator).
# Starts a gateway and the mock helper with temporary directories as XDG_* on separate ports (never touches the
# resident gateway; the paths are checked with scripts/lib/test-sandbox.sh before anything starts), and checks:
#   1. on the original port: passkey enrollment -> login -> video (browser language English)
#   2. y2-remotectl changes the device defaults at once (low-latency playback off, HUD details open, display language
#      Japanese) and changes the listen port (restart)
#   3. on the new port, the passkey logs in without re-enrolling, the device defaults are used (the page switches to
#      Japanese although the browser is English, because the device has no language choice of its own), and the
#      "Keep these settings" button of the pending-confirmation banner confirms the change
#   4. the confirmation reached the gateway (status has no pending confirmation, the last result is confirmed by the
#      client), the settings are in the configuration file, and the credentials file is still named after the RP ID
#
# Usage: ./scripts/test-settings-chrome.sh [time limit in seconds (default 120)]   (ports 18650-18661 by default; Y2_TEST_SETTINGS_CHROME_PORT)
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init
secs=${1:-120}
p1=${Y2_TEST_SETTINGS_CHROME_PORT:-18650}
p2=$((p1 + 10))

chrome=$(command -v google-chrome || command -v chromium || command -v chromium-browser || true)
if [[ -z $chrome ]]; then
  echo "Chrome/Chromium not found" >&2
  exit 1
fi
tmp=$(mktemp -d /tmp/y2-test-settings-chrome.XXXXXX)
bin="$tmp/bin"
mkdir -p "$bin" "$tmp/config"
mkdir -m 700 "$tmp/run"
envs=(XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config" XDG_STATE_HOME="$tmp/state")
pids=()
# shellcheck disable=SC2329 # called from the trap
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
  echo "FAIL: $*" >&2
  tail -n 40 "$tmp/gateway.log" >&2 || true
  echo "result: FAILED" >&2
  exit 1
}

conf="$tmp/config/gateway.conf"
# Refuse to start if any path used below overlaps the resident y2-remote's sockets, configuration or state
y2_sandbox_guard "$tmp" "$tmp/run" "$tmp/config" "$tmp/state" "$tmp/run/y2-remote" "$tmp/run/y2-remote/admin.sock" \
  "$tmp/config/y2-remote" "$tmp/config/y2-remote/credentials" "$tmp/state/y2-remote" "$tmp/state/y2-remote/audit.log" \
  "$conf" "$Y2_SELFTEST_PROFILE_ROOT"

CGO_ENABLED=0 go build -o "$bin/gateway" ./gateway/cmd/gateway
CGO_ENABLED=0 go build -o "$bin/mockhelper" ./mockhelper
CGO_ENABLED=0 go build -o "$bin/selftest-cdp" ./gateway/cmd/selftest-cdp
CGO_ENABLED=0 go build -o "$bin/y2-remotectl" ./gateway/cmd/y2-remotectl

printf 'listen = 127.0.0.1:%d\nice-port = %d\n' "$p1" "$((p1 + 1))" >"$conf"
chmod 600 "$conf"

env "${envs[@]}" "$bin"/mockhelper >"$tmp/mock.log" 2>&1 &
pids+=($!)
env "${envs[@]}" "$bin"/gateway -dev-selftest -config "$conf" -web web -settings-trial 90s >"$tmp/gateway.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 50); do
  curl -fsS -o /dev/null -H "Host: localhost:$p1" "http://127.0.0.1:$p1/" 2>/dev/null && break
  sleep 0.2
done
enroll_out=$(env "${envs[@]}" "$bin"/gateway enroll --admin --label selftest-settings)
url=$(grep -o "http://localhost:$p1/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out") || fail "no enrollment URL was issued"
url=${url/\#token=/#selftest\&video\&token=}
creds_before=$(ls "$tmp/config/y2-remote/credentials/")

# y2-remotectl talks to the temporary gateway's admin socket ($tmp/run/y2-remote/admin.sock) through the temporary XDG_*
ctl="env XDG_RUNTIME_DIR=$tmp/run XDG_CONFIG_HOME=$tmp/config XDG_STATE_HOME=$tmp/state $bin/y2-remotectl"
cmd="$ctl config set client-low-latency=false client-hud-details=true client-language=ja && $ctl config set listen=127.0.0.1:$p2 --yes"
"$bin"/selftest-cdp -chrome "$chrome" -url "$url" -video-only -lang en -timeout "${secs}s" \
  -settings-cmd "$cmd" -settings-url "http://localhost:$p2/enroll#selftest&video" -settings-want-defaults "lowlat=0 cursor=1 hud=1 lang=ja" ||
  fail "the browser check failed"

st=$($ctl status --json)
python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d.get("trial") is None, d; assert d["last"]["result"]=="confirmed" and d["last"]["by"]=="client", d["last"]' "$st" ||
  fail "the client's confirmation did not reach the gateway: $st"
grep -qx "listen = 127.0.0.1:$p2" "$conf" || fail "the confirmed listen setting is not in the configuration file"
grep -qx "client-language = ja" "$conf" || fail "the client-language setting is not in the configuration file"
[[ $(ls "$tmp/config/y2-remote/credentials/") == "$creds_before" ]] || fail "the credentials file changed"
grep -q '"by":"client".*"event":"settings_confirm"' "$tmp/state/y2-remote/audit.log" || fail "no client confirmation in the audit log"
echo "settings change in the browser: all OK (logged in on the new port $p2 without re-enrolling, device defaults including the display language ja, confirmed from the pending-confirmation banner)"
echo "result: OK"
