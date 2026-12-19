#!/usr/bin/env bash
# Connects helper-linux (the real GNOME desktop) to a gateway and checks, with headless Chrome, everything up to
# "enroll -> log in -> receive video". **No input is sent at all** (#selftest-video).
#
# - Headless Chrome, so the received video is not shown on screen (no screen-in-screen when shown on the same machine)
# - The gateway's credentials, audit log and sockets are in a temporary directory (XDG_* replaced); the real ones are
#   not touched
# - helper-linux uses the real session bus and PipeWire (it shares this user's GNOME desktop; the top bar shows the
#   screen sharing indicator only while a client is connected). Only its socket and XDG_STATE_HOME are in the
#   temporary directory; these paths are checked against the resident paths (scripts/lib/test-sandbox.sh)
# - helper-linux runs with -text-method clipboard (so that the IBus global engine is not switched; no input is sent,
#   so the clipboard is not touched either)
# - Checks: video received and the encoder shown, profile-level-id derived from the SPS, screen sharing stopping when
#   the client disconnects (capture_stop)
# - Listens on its own ports (18463/18464 by default) and cleans up at the end
#
# Usage: ./scripts/selftest-helper-linux.sh [time limit in seconds (default 40)]
#   Y2_HELPER_ARGS passes extra arguments to helper-linux (e.g. Y2_HELPER_ARGS="-encoder x264")
#   Y2_SELFTEST_CAPTURE=1 also builds y2-capture (capture/) and puts it next to the helper (the path that receives the
#   cursor as metadata). By default it is not there (checks that the helper cannot find y2-capture and falls back to
#   drawing the cursor into the video)
#   Y2_SELFTEST_CAPTURE=fake puts a fake y2-capture that passes only --check and fails to start (checks that when it
#   becomes unusable during a session, the helper closes the connection and recreates the session with the cursor
#   drawn into the video)
#   Y2_SELFTEST_IDLE=1 shortens the gateway's idle disconnect (-idle-timeout 10s, -idle-warn 4s) and checks that after
#   the warning and the disconnect the helper stops screen sharing (capture_stop; the top bar indicator disappears).
#   No input is sent at all (2026-12-19)
# Executables are built in the temporary directory (the repository's bin/ is used by the resident units, so it is not
# replaced; since 2026-12-15)
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init
secs=${1:-40}
port=${Y2_SELFTEST_PORT:-18463}
ice_port=$((port + 1))

chrome=$(command -v google-chrome || command -v chromium || command -v chromium-browser || true)
if [[ -z $chrome ]]; then
  echo "Chrome/Chromium not found" >&2
  exit 1
fi

tmp=$(mktemp -d /tmp/y2-selftest-hl.XXXXXX)
y2_sandbox_env "$tmp"
envs=("${y2_sandbox_envs[@]}")
mkdir -m 700 "$tmp/run/y2-remote" "$tmp/bin"
y2_sandbox_guard "$tmp/run/y2-remote/helper.sock" "$tmp/run/y2-remote/admin.sock" "$tmp/state/y2-remote" "$tmp/config/y2-remote"
bin=$tmp/bin
pids=()
# shellcheck disable=SC2329 # called from the trap
cleanup() {
  # Stop in the reverse order of starting (gateway -> helper)
  local i
  for ((i = ${#pids[@]} - 1; i >= 0; i--)); do
    kill "${pids[i]}" 2>/dev/null || true
    wait "${pids[i]}" 2>/dev/null || true
  done
  # Stop Chrome left over when selftest-cdp was killed (only those using this script's profiles), then remove
  pkill -KILL -f -- "--user-data-dir=$tmp/chrome/" 2>/dev/null || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT # Ctrl+C and TERM also go through the EXIT trap (cleanup)
trap 'exit 143' TERM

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
echo "fake y2-capture: failing to start" >&2
exit 1
FAKE
  chmod +x "$bin/y2-capture"
fi
# Headless Chrome's temporary profiles go inside this temporary directory (selftest-cdp removes them after each run;
# leftovers are removed above)
export Y2_SELFTEST_PROFILE_ROOT="$tmp/chrome"

# shellcheck disable=SC2086 # pass the space-separated extra arguments as they are
XDG_STATE_HOME="$tmp/state" "$bin/helper-linux" -config none -socket "$tmp/run/y2-remote/helper.sock" -text-method clipboard ${Y2_HELPER_ARGS:-} >"$tmp/helper.log" 2>&1 &
pids+=($!)
gw_extra=()
if [[ ${Y2_SELFTEST_IDLE:-} == 1 ]]; then
  gw_extra=(-idle-timeout 10s -idle-warn 4s)
fi
env "${envs[@]}" "$bin/gateway" -dev-selftest -config none -web web -listen "127.0.0.1:$port" -ice-port "$ice_port" "${gw_extra[@]}" >"$tmp/gateway.log" 2>&1 &
pids+=($!)

for _ in $(seq 1 50); do
  curl -fsS -o /dev/null -H "Host: localhost:$port" "http://127.0.0.1:$port/" 2>/dev/null && break
  sleep 0.2
done

enroll_out=$(env "${envs[@]}" "$bin/gateway" enroll --admin --label selftest)
url=$(grep -o "http://localhost:$port/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out")
url=${url/\#token=/#selftest\&video\&token=}

status=0
# On the y2-capture path, also check toggling "draw the host cursor locally" (a round trip without disconnecting; no input sent)
cdp_extra=()
if [[ ${Y2_SELFTEST_CAPTURE:-} == 1 ]]; then
  cdp_extra=(-cursor-toggle)
fi
if [[ ${Y2_SELFTEST_IDLE:-} == 1 ]]; then
  cdp_extra+=(-idle -idle-no-input)
fi
# The video info is the client's HUD text "<width>×<height>@<fps> <encoder>" (web/app.js)
"$bin/selftest-cdp" -chrome "$chrome" -url "$url" -video-only "${cdp_extra[@]}" \
  -want-video-info '^[0-9]+×[0-9]+@[0-9]+ (vah264enc|vah264lpenc|x264enc)$' -timeout "${secs}s" || status=$?

cdp_end=$(date +%s.%N)

if [[ ${Y2_SELFTEST_IDLE:-} == 1 ]]; then
  # Idle disconnect: the gateway disconnected, and the helper stopped screen sharing while Chrome was still open
  # (selftest-cdp waits 4 s after the disconnect)
  python3 - "$tmp/gateway.log" "$tmp/helper.log" "$cdp_end" <<'PY' || status=1
import re, sys
from datetime import datetime
def first(path, pat):
    for l in open(path):
        if pat in l:
            m = re.search(r"time=(\S+)", l)
            return datetime.fromisoformat(m.group(1)).timestamp() if m else None
    return None
idle = first(sys.argv[1], 'msg="disconnecting due to inactivity"')
stop = first(sys.argv[2], "screen sharing session stopped")
end = float(sys.argv[3])
if idle is None:
    print("FAIL the gateway did not disconnect for inactivity", file=sys.stderr); sys.exit(1)
if stop is None or not (idle <= stop < end):
    print("FAIL after the idle disconnect, the helper did not stop screen sharing while Chrome was open", file=sys.stderr); sys.exit(1)
print("ok   the helper stopped screen sharing %.2f s after the idle disconnect (Chrome was still open; the top bar indicator disappears)" % (stop - idle))
PY
fi

# After the client disconnects, screen sharing stops while the gateway keeps running
stopped=0
for _ in $(seq 1 30); do
  if grep -q "screen sharing session stopped" "$tmp/helper.log"; then stopped=1; break; fi
  sleep 0.2
done
echo "--- helper-linux log (excerpt)"
grep -E "screen sharing|video parameters|encoder started|gateway|released|y2-capture|cursor|WARN|ERROR" "$tmp/helper.log" | cut -c1-220 || true
echo "--- gateway log (excerpt)"
grep -E "connected to the helper|screen capture|profile-level-id|helper video parameters|WebRTC connection state|session statistics|idle|inactivity|client disconnected|ERROR" "$tmp/gateway.log" | cut -c1-220 || true
if ((stopped == 1)); then
  echo "ok   screen sharing stopped when the client disconnected (the gateway is still running)"
else
  echo "FAIL screen sharing does not stop after the client disconnected" >&2
  status=1
fi
if grep -q "profile-level-id used for H.264 negotiation.*level=4.0\|profile-level-id used for H.264 negotiation.*level=3.1" "$tmp/gateway.log" &&
  ! grep -q "negotiating with the default profile-level-id" "$tmp/gateway.log"; then
  echo "ok   negotiated with the profile-level-id derived from the SPS"
else
  echo "FAIL could not derive the profile-level-id from the SPS" >&2
  status=1
fi
if [[ ${Y2_SELFTEST_CAPTURE:-} == 1 ]]; then
  if grep -q "cursor_metadata=true" "$tmp/helper.log" && grep -q "encoder started.*capture=true" "$tmp/helper.log"; then
    echo "ok   ran on the y2-capture path that receives the cursor as metadata"
  else
    echo "FAIL did not run on the y2-capture path" >&2
    status=1
  fi
elif [[ ${Y2_SELFTEST_CAPTURE:-} == fake ]]; then
  if grep -q "falling back to drawing the cursor into the video" "$tmp/helper.log" && grep -q "cursor_metadata=false" "$tmp/helper.log" &&
    ! grep -q "using x264enc from now on" "$tmp/helper.log"; then
    echo "ok   y2-capture became unusable, so the session was recreated with the cursor drawn into the video (VA-API kept)"
  else
    echo "FAIL did not fall back to drawing the cursor into the video when y2-capture became unusable" >&2
    status=1
  fi
elif grep -q "cursor_metadata=false" "$tmp/helper.log" && grep -q "y2-capture not found" "$tmp/helper.log"; then
  echo "ok   y2-capture is absent, so it ran with the cursor drawn into the video"
else
  echo "FAIL wrong mode without y2-capture" >&2
  status=1
fi
if grep -q 'msg="input injection' "$tmp/helper.log"; then
  echo "FAIL the helper received input (this test should send none)" >&2
  status=1
fi
exit "$status"
