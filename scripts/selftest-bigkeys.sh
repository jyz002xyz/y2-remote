#!/usr/bin/env bash
# Checks the big keys of the client's own keyboard, its keys with the places of a Mac's, and the touch bar in headless
# Chrome (gateway/cmd/selftest-cdp/bigkeys.go, mackeys.go, touchbar.go) with a gateway and a mock helper of its own:
# temporary directories as XDG_*, separate ports (18483/18484 by default).
# selftest-chrome.sh runs it beside its other checks; it also runs alone, in about five minutes.
#
# Usage: ./scripts/selftest-bigkeys.sh [time limit in seconds (default 600; raised from 330 when the checks of the Mac
# keys and the touch bar were added, with which it takes about 300 alone)]
# Y2_SELFTEST_BIN=DIR uses the executables there instead of building them. Y2_HUD_SHOTS=DIR keeps screenshots.
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init
secs=${1:-600}
port=${Y2_SELFTEST_BIG_PORT:-18483}

chrome=$(command -v google-chrome || command -v chromium || command -v chromium-browser || true)
if [[ -z $chrome ]]; then
  echo "Chrome/Chromium not found" >&2
  exit 1
fi

tmp=$(mktemp -d /tmp/y2-selftest-big.XXXXXX)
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
# Refuse to start if any path used below overlaps the resident y2-remote's sockets, configuration or state
y2_sandbox_guard "$tmp" "$tmp/run" "$tmp/config" "$tmp/state" "$tmp/run/y2-remote" "$tmp/config/y2-remote" "$tmp/state/y2-remote" \
  "$tmp/state/y2-remote/audit.log" "$tmp/config/y2-remote/credentials" "$Y2_SELFTEST_PROFILE_ROOT"

bin=${Y2_SELFTEST_BIN:-}
if [[ -z $bin ]]; then
  bin="$tmp/bin"
  mkdir -p "$bin"
  CGO_ENABLED=0 go build -o "$bin/gateway" ./gateway/cmd/gateway
  CGO_ENABLED=0 go build -o "$bin/mockhelper" ./mockhelper
  CGO_ENABLED=0 go build -o "$bin/selftest-cdp" ./gateway/cmd/selftest-cdp
fi

env "${envs[@]}" "$bin"/mockhelper >"$tmp/mock.log" 2>&1 &
pids+=($!)
env "${envs[@]}" "$bin"/gateway -dev-selftest -config none -web web -host-layout jp -listen "127.0.0.1:$port" -ice-port "$((port + 1))" >"$tmp/gateway.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 50); do
  curl -fsS -o /dev/null -H "Host: localhost:$port" "http://127.0.0.1:$port/" 2>/dev/null && break
  sleep 0.2
done
enroll_out=$(env "${envs[@]}" "$bin"/gateway enroll --admin --label selftest-big)
url=$(grep -o "http://localhost:$port/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out")
url=${url/\#token=/#selftest\&token=}

status=0
"$bin"/selftest-cdp -chrome "$chrome" -url "$url" -lang en -touch-url "http://localhost:$port/?touch#selftest-touch" -big-keys \
  -timeout "${secs}s" ${Y2_HUD_SHOTS:+-hud-shots "$Y2_HUD_SHOTS"} || status=$?
if ((status != 0)); then
  echo "--- gateway log (big keys)" >&2
  tail -n 30 "$tmp/gateway.log" >&2
fi
exit "$status"
