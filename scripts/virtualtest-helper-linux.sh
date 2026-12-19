#!/usr/bin/env bash
# Checks helper-linux's virtual monitor mode (-capture virtual) in the seat0 session (input goes only to test windows).
#
# **Before running this, tell the user at the desktop "I am about to run the virtual monitor test (a virtual monitor
# will be added for a while)" and get their consent.** While screen sharing, a virtual monitor (1280x720 by default) is
# added, the pointer moves onto it, keys and pointer events are injected into a Chrome test window opened on it, and
# the IBus global engine is switched temporarily. The clipboard is not used (IBus method only).
#
#   0. Record the IBus global engine, the clipboard (SHA-256 and length) and the monitor layout before the test
#   1. Start helper-linux with -capture virtual and start screen sharing (a virtual monitor appears); move the pointer
#      to the center of the virtual monitor
#   2. Open the Chrome test window (kiosk mode; it is placed on the monitor with the pointer = the virtual monitor).
#      Input is sent only after checking that the window is on the virtual monitor and has focus
#   3. Stop screen sharing; check that the virtual monitor is gone and that the engine and the clipboard are the same
#      as before the test
#
# Sandbox: the helper keeps the real XDG_RUNTIME_DIR and XDG_CONFIG_HOME (Wayland, D-Bus and the IBus address need
# them) but uses a temporary XDG_STATE_HOME and a socket in the temporary directory; these paths are checked against
# the resident paths (scripts/lib/test-sandbox.sh).
#
# Usage: ./scripts/virtualtest-helper-linux.sh [WIDTHxHEIGHT]
# shellcheck disable=SC2034 # *_pid are referenced by name from stop_pid
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init
size=${1:-1280x720}
vw=${size%x*}
vh=${size#*x}

chrome=$(command -v google-chrome || command -v chromium || true)
[[ -n $chrome ]] || { echo "Chrome not found" >&2; exit 1; }

tmp=$(mktemp -d /tmp/y2-virtualtest.XXXXXX)
y2_sandbox_env "$tmp"
mkdir -m 700 "$tmp/win" "$tmp/flags" "$tmp/bin"
bin=$tmp/bin
state=$tmp/state/y2-remote/ibus-engine-before
y2_sandbox_guard "$tmp/h.sock" "$tmp/state/y2-remote"
helper_pid=
spike_pid=
win_pid=
stop_pid() {
  local p=${!1}
  if [[ -n $p ]]; then
    kill "$p" 2>/dev/null || true
    wait "$p" 2>/dev/null || true
    printf -v "$1" '%s' ""
  fi
}
# shellcheck disable=SC2329 # called from the trap
cleanup() {
  stop_pid spike_pid
  stop_pid helper_pid
  stop_pid win_pid
  rm -rf "$tmp"
}
trap cleanup EXIT

# Executables go to the temporary directory (the repository's bin/ may be used by the resident units)
CGO_ENABLED=0 go build -o "$bin/helper-linux" ./helper-linux/cmd/helper-linux
CGO_ENABLED=0 go build -o "$bin/spike" ./helper-linux/cmd/spike

engine() { WAYLAND_DISPLAY=wayland-0 ibus engine 2>/dev/null || echo "(unreadable)"; }
status=0
ok() { echo "ok   $1"; }
ng() {
  echo "FAIL $1" >&2
  status=1
}

echo "=== 0. State before the test"
engine_before=$(engine)
clip_before=$("$bin/spike" clipread)
mon_before=$("$bin/spike" monitors)
echo "IBus global engine: $engine_before"
echo "$clip_before"
echo "monitors: $mon_before"

echo "=== 1. helper-linux (-capture virtual -virtual-size $size)"
XDG_STATE_HOME="$tmp/state" "$bin/helper-linux" -config none -socket "$tmp/h.sock" -capture virtual -virtual-size "$size" -debug >"$tmp/helper.log" 2>&1 &
helper_pid=$!
sleep 1.5
"$bin/spike" virtualtest -socket "$tmp/h.sock" -win-dir "$tmp/win" -flag-dir "$tmp/flags" -width "$vw" -height "$vh" &
spike_pid=$!
while [[ ! -e $tmp/flags/ready ]]; do
  if ! kill -0 "$spike_pid" 2>/dev/null; then
    wait "$spike_pid" || true
    spike_pid=
    echo "aborted while checking the virtual monitor (no input was sent)" >&2
    grep -E "WARN|ERROR|virtual|screen sharing" "$tmp/helper.log" | cut -c1-220 >&2 || true
    exit 1
  fi
  sleep 0.2
done

echo "=== 2. Chrome test window (on the virtual monitor)"
"$bin/spike" testwin -dir "$tmp/win" -chrome "$chrome" &
win_pid=$!
for _ in $(seq 1 40); do
  "$bin/spike" testwin-focus -dir "$tmp/win" >/dev/null 2>&1 && break
  sleep 0.5
done
"$bin/spike" testwin-focus -dir "$tmp/win" >/dev/null 2>&1 || { echo "the test window has no focus; aborting without sending input" >&2; exit 1; }
echo "  focused"
touch "$tmp/flags/next"
wait "$spike_pid" || status=$?
spike_pid=
echo "--- Chrome test window record"
"$bin/spike" testwin-log -dir "$tmp/win" || true

echo "=== 3. Stop, and the state after the test"
kill -TERM "$helper_pid"
wait "$helper_pid" || true
helper_pid=
stop_pid win_pid
sleep 1
echo "--- helper-linux log (excerpt)"
grep -E "screen sharing|virtual|IBus|committed text|released|keyframe|video parameters|WARN|ERROR|exited" "$tmp/helper.log" |
  sed -E 's/^time=[^ ]+T([0-9:.]+)([+-][0-9:]+|Z)/\1/' | cut -c1-220 || true
mon_after=$("$bin/spike" monitors)
engine_after=$(engine)
clip_after=$("$bin/spike" clipread)
echo "monitors: $mon_after (before the test: $mon_before)"
echo "IBus global engine: $engine_after (before the test: $engine_before)"
echo "$clip_after"
if [[ $mon_after == "$mon_before" ]]; then ok "the virtual monitor is gone and the monitor layout is the same as before the test"; else ng "the monitor layout differs from before the test"; fi
if [[ $engine_after == "$engine_before" ]]; then ok "the IBus global engine is restored"; else ng "the IBus global engine is not restored"; fi
if [[ ! -e $state ]]; then ok "no record file of the engine before switching is left"; else ng "a record file is left: $state"; fi
if [[ $clip_after == "$clip_before" ]]; then ok "the clipboard content is unchanged"; else ng "the clipboard content changed"; fi
exit "$status"
