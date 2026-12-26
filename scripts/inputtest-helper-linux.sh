#!/usr/bin/env bash
# Checks helper-linux's input injection, and committed-text input through the IBus engine, on the real desktop
# (input goes only to test windows).
#
# **Get the consent of the user at the desktop before running this.** It injects keys and pointer events into the real
# desktop and temporarily switches the IBus global engine.
#
# 0. Record the IBus global engine and the clipboard content (SHA-256 and length) before the test
# 1. Chrome test window (kiosk mode = full screen; records and shows the events it receives)
#    A: send fixed input directly to helper-linux over IPC (focus is checked for each group; aborts if it is lost)
#       If the committed text does not reach Chrome, run A again with Chrome started with --enable-wayland-ime
#    B: connect a gateway, and send the input of the headless Chrome client selftest (#selftest)
# 2. Terminal test window (a separate Ptyxis instance that runs, without a shell, a program that only shows the bytes it
#    receives; nothing runs on Enter)
#    T: send keys and committed text directly to helper-linux over IPC
# 3. Check that the IBus global engine after the test is the same as before, that no record file is left, and that the
#    clipboard content is the same as before
#
# Sandbox: the gateway runs with temporary XDG directories. The helpers keep the real XDG_RUNTIME_DIR and
# XDG_CONFIG_HOME (Wayland, D-Bus, PipeWire and the IBus address need them) but use a temporary XDG_STATE_HOME and
# sockets in the temporary directory; every such path is checked against the resident paths (scripts/lib/test-sandbox.sh).
#
# Usage: ./scripts/inputtest-helper-linux.sh
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init

chrome=$(command -v google-chrome || command -v chromium || true)
[[ -n $chrome ]] || { echo "Chrome not found" >&2; exit 1; }
command -v ptyxis >/dev/null || { echo "Ptyxis not found" >&2; exit 1; }

tmp=$(mktemp -d /tmp/y2-inputtest.XXXXXX)
y2_sandbox_env "$tmp"
envs=("${y2_sandbox_envs[@]}")
mkdir -m 700 "$tmp/run/y2-remote" "$tmp/win" "$tmp/term" "$tmp/bin"
win=$tmp/win
term=$tmp/term
state=$tmp/state/y2-remote/ibus-engine-before
y2_sandbox_guard "$tmp/a.sock" "$tmp/t.sock" "$tmp/run/y2-remote/helper.sock" "$tmp/state/y2-remote" "$tmp/config/y2-remote"
# The resident helper's record (only checked for information, never written)
resident_state=${XDG_STATE_HOME:-$HOME/.local/state}/y2-remote/ibus-engine-before
pids=()
win_pid=
term_pid=
# shellcheck disable=SC2329 # called from the trap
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

# Executables go to the temporary directory (the repository's bin/ may be used by the resident units)
bin=$tmp/bin
CGO_ENABLED=0 go build -o "$bin/gateway" ./gateway/cmd/gateway
CGO_ENABLED=0 go build -o "$bin/helper-linux" ./helper-linux/cmd/helper-linux
CGO_ENABLED=0 go build -o "$bin/selftest-cdp" ./gateway/cmd/selftest-cdp
CGO_ENABLED=0 go build -o "$bin/spike" ./helper-linux/cmd/spike

engine() { WAYLAND_DISPLAY=wayland-0 ibus engine 2>/dev/null || echo "(unreadable)"; }
short_time() { sed -E 's/^time=[^ ]+T([0-9:.]+)([+-][0-9:]+|Z)/\1/'; }
helper_log() {
  grep -E "IBus|committed text|released|screen sharing|injection failed|WARN|ERROR" "$1" | short_time | cut -c1-220 || true
}
helper() { # helper-linux with a temporary XDG_STATE_HOME (the IBus engine record goes there)
  # exec: "helper &" runs in a subshell, and the kill in stop_pids must reach the helper itself
  XDG_STATE_HOME="$tmp/state" exec "$bin/helper-linux" "$@"
}
wait_focus() { # $1: testwin-focus / termwin-focus, $2: directory
  local _
  for _ in $(seq 1 40); do
    if "$bin/spike" "$1" -dir "$2" >/dev/null 2>&1; then return 0; fi
    sleep 0.5
  done
  return 1
}

# During the test, record every 0.2 s the input sources gnome-shell knows (gsettings sources / mru-sources / current)
# and IBus's actual global engine (read only). Written only when something changes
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
echo "=== 0. State before the test"
engine_before=$(engine)
echo "gsettings sources: $(gsettings get org.gnome.desktop.input-sources sources)"
echo "gsettings mru-sources: $(gsettings get org.gnome.desktop.input-sources mru-sources)"
echo "gsettings current (old key): $(gsettings get org.gnome.desktop.input-sources current 2>/dev/null || echo none)"
sampler &
pids_sampler=$!
clip_before=$("$bin/spike" clipread)
echo "IBus global engine: $engine_before"
echo "$clip_before"
if [[ -e $resident_state ]]; then
  echo "the resident helper's record file $resident_state exists (helper-linux restores it at its next start)"
fi
status=0

stage_a() { # $1: label
  helper -config none -socket "$tmp/a.sock" -debug >"$tmp/helper-a.log" 2>&1 &
  pids+=($!)
  sleep 1
  "$bin/spike" inject -socket "$tmp/a.sock" -dir "$win" -mode chrome || status=$?
  sleep 1.5
  stop_pids
  echo "--- helper-linux log ($1, excerpt)"
  helper_log "$tmp/helper-a.log"
  echo "IBus global engine (after $1): $(engine)"
}

open_win() { # $1: extra arguments
  # shellcheck disable=SC2086
  "$bin/spike" testwin -dir "$win" -chrome "$chrome" $1 &
  win_pid=$!
  echo "--- waiting for the Chrome test window to get focus (up to 20 s; click the window if it does not)"
  if ! wait_focus testwin-focus "$win"; then
    echo "the test window has no focus; aborting without sending input" >&2
    exit 1
  fi
  echo "  focused"
}

echo "=== 1A. Chrome test window: send directly to helper-linux over IPC"
open_win ""
stage_a "1A"
echo "--- test window record (after 1A)"
"$bin/spike" testwin-log -dir "$win" | tee "$tmp/win-a.txt"
((status == 0)) || { echo "1A aborted" >&2; exit "$status"; }
ime_flag=""
# The committed text under test contains the Japanese word below (helper-linux/cmd/spike)
if ! grep -q '^text field content: .*日本語' "$tmp/win-a.txt"; then
  echo "=== 1A'. The committed text did not reach Chrome; again with Chrome started with --enable-wayland-ime"
  close_win
  ime_flag="-wayland-ime"
  open_win "$ime_flag"
  stage_a "1A'"
  echo "--- test window record (after 1A')"
  "$bin/spike" testwin-log -dir "$win"
  ((status == 0)) || { echo "1A' aborted" >&2; exit "$status"; }
fi

echo "=== 1B. Through the gateway (input of the headless Chrome client selftest)"
"$bin/spike" testwin-focus -dir "$win" >/dev/null || { echo "focus was lost; aborting 1B" >&2; exit 1; }
port=18473
helper -config none -socket "$tmp/run/y2-remote/helper.sock" -debug >"$tmp/helper-b.log" 2>&1 &
pids+=($!)
env "${envs[@]}" "$bin/gateway" -dev-selftest -config none -web web -listen "127.0.0.1:$port" -ice-port $((port + 1)) -debug >"$tmp/gateway.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 50); do
  curl -fsS -o /dev/null -H "Host: localhost:$port" "http://127.0.0.1:$port/" 2>/dev/null && break
  sleep 0.2
done
url=$(env "${envs[@]}" "$bin/gateway" enroll --admin --label inputtest | grep -o "http://localhost:$port/enroll#token=[A-Za-z0-9_-]*")
url=${url/\#token=/#selftest\&token=}
export Y2_SELFTEST_PROFILE_ROOT="$tmp/chrome"
"$bin/selftest-cdp" -chrome "$chrome" -url "$url" -video-only -timeout 40s -linger 5s | grep -E '^result|✘' || status=$?
sleep 1.5
echo "--- helper-linux log (1B, excerpt)"
helper_log "$tmp/helper-b.log"
echo "--- gateway log (1B, excerpt)"
grep -E "screen capture|profile-level-id" "$tmp/gateway.log" | short_time | cut -c1-200 || true
stop_pids
echo "--- test window record (after 1B)"
"$bin/spike" testwin-log -dir "$win" | tail -16
echo "IBus global engine (after 1B): $(engine)"
close_win
((status == 0)) || { echo "1B failed" >&2; exit "$status"; }

echo "=== 2T. Terminal test window (no shell): send directly to helper-linux over IPC"
"$bin/spike" termwin -dir "$term" &
term_pid=$!
echo "--- waiting for the terminal test window to get focus (up to 20 s; click the window if it does not)"
if ! wait_focus termwin-focus "$term"; then
  echo "the terminal test window has no focus; aborting without sending input" >&2
  exit 1
fi
echo "  focused"
helper -config none -socket "$tmp/t.sock" -debug >"$tmp/helper-t.log" 2>&1 &
pids+=($!)
sleep 1
"$bin/spike" inject -socket "$tmp/t.sock" -dir "$term" -mode term || status=$?
sleep 0.5
stop_pids
echo "--- helper-linux log (2T, excerpt)"
helper_log "$tmp/helper-t.log"
echo "--- terminal test window record"
"$bin/spike" termwin-log -dir "$term"
close_term
((status == 0)) || { echo "2T aborted" >&2; exit "$status"; }

kill "$pids_sampler" 2>/dev/null || true
echo "=== 3. State after the test"
echo "gsettings sources: $(gsettings get org.gnome.desktop.input-sources sources)"
echo "gsettings mru-sources: $(gsettings get org.gnome.desktop.input-sources mru-sources)"
echo "--- input sources and IBus engine during the test (only changes)"
cat "$tmp/sampler.log"
engine_after=$(engine)
clip_after=$("$bin/spike" clipread)
echo "IBus global engine: $engine_after (before the test: $engine_before)"
echo "$clip_after"
if [[ $engine_after == "$engine_before" ]]; then echo "ok   the IBus global engine is restored"; else echo "FAIL the IBus global engine is not restored" >&2; status=1; fi
if [[ ! -e $state ]]; then echo "ok   no record file of the engine before switching is left"; else echo "FAIL a record file is left: $state" >&2; status=1; fi
if [[ $clip_after == "$clip_before" ]]; then echo "ok   the clipboard content is unchanged"; else echo "FAIL the clipboard content changed" >&2; status=1; fi
[[ -z $ime_flag ]] || echo "note: Chrome received the committed text only with --enable-wayland-ime"
exit "$status"
