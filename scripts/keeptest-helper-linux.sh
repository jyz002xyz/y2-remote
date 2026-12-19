#!/usr/bin/env bash
# Checks, on the real desktop, the approach of keeping the IBus connection (decided 2026-12-15) and switching the
# committed-text input method (input goes only to test windows).
#
# **Get the consent of the user at the desktop before running this.** It injects keys and pointer events into the real
# desktop and temporarily switches the IBus global engine. **In the clipboard-method stage it overwrites the clipboard
# with the test string** (the previous content cannot be restored).
#
# During a single helper-linux run, one IPC connection starts and stops screen sharing twice.
#   0. Record the IBus global engine, the input sources (gsettings) and the clipboard (SHA-256 and length) before the test
#   1. Into the terminal test window (a separate Ptyxis instance that runs no shell and only shows the bytes it receives):
#      committed text through IBus (including emoji) and keys. After stopping, the engine is restored and the
#      clipboard is unchanged
#   2. Into the Chrome test window (kiosk mode): committed text through IBus -> clipboard -> IBus.
#      After stopping, the engine is restored
#   3. Exit helper-linux (closing the registered connection); the engine stays as it was, no record file is left, and
#      the clipboard holds only the string sent with the clipboard method
#
# Sandbox: the helper keeps the real XDG_RUNTIME_DIR and XDG_CONFIG_HOME (Wayland, D-Bus and the IBus address need
# them) but uses a temporary XDG_STATE_HOME and a socket in the temporary directory; these paths are checked against
# the resident paths (scripts/lib/test-sandbox.sh).
#
# Usage: ./scripts/keeptest-helper-linux.sh
# shellcheck disable=SC2034 # *_pid are referenced by name from stop_pid
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init

chrome=$(command -v google-chrome || command -v chromium || true)
[[ -n $chrome ]] || { echo "Chrome not found" >&2; exit 1; }
command -v ptyxis >/dev/null || { echo "Ptyxis not found" >&2; exit 1; }

tmp=$(mktemp -d /tmp/y2-keeptest.XXXXXX)
y2_sandbox_env "$tmp"
mkdir -m 700 "$tmp/win" "$tmp/term" "$tmp/flags" "$tmp/bin"
win=$tmp/win
term=$tmp/term
bin=$tmp/bin
state=$tmp/state/y2-remote/ibus-engine-before
y2_sandbox_guard "$tmp/h.sock" "$tmp/state/y2-remote"
# The resident helper's record (only checked for information, never written)
resident_state=${XDG_STATE_HOME:-$HOME/.local/state}/y2-remote/ibus-engine-before
# Test data: Japanese text, sent with the clipboard method and compared afterwards
clip_text="クリップボード方式"
helper_pid=
spike_pid=
sampler_pid=
win_pid=
term_pid=
# shellcheck disable=SC2329 # called from the trap
stop_pid() { # $1: variable name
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

# Executables go to the temporary directory (the repository's bin/ may be used by the resident units)
CGO_ENABLED=0 go build -o "$bin/helper-linux" ./helper-linux/cmd/helper-linux
CGO_ENABLED=0 go build -o "$bin/spike" ./helper-linux/cmd/spike

engine() { WAYLAND_DISPLAY=wayland-0 ibus engine 2>/dev/null || echo "(unreadable)"; }
listed() { WAYLAND_DISPLAY=wayland-0 ibus list-engine 2>/dev/null | grep -c 'y2-remote-commit' || true; }
wait_focus() { # $1: testwin-focus / termwin-focus, $2: directory
  local _
  for _ in $(seq 1 40); do
    if "$bin/spike" "$1" -dir "$2" >/dev/null 2>&1; then return 0; fi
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
ok() { echo "ok   $1"; }
ng() {
  echo "FAIL $1" >&2
  status=1
}

echo "=== 0. State before the test"
engine_before=$(engine)
echo "gsettings sources: $(gsettings get org.gnome.desktop.input-sources sources)"
echo "gsettings mru-sources: $(gsettings get org.gnome.desktop.input-sources mru-sources)"
echo "IBus global engine: $engine_before"
echo "y2-remote-commit in the engine list: $(listed)"
clip_before=$("$bin/spike" clipread)
echo "$clip_before"
[[ ! -e $resident_state ]] || echo "the resident helper's record file $resident_state exists (helper-linux restores it at its next start)"
sampler &
sampler_pid=$!

echo "=== 1. Open the terminal test window and start helper-linux"
"$bin/spike" termwin -dir "$term" &
term_pid=$!
echo "--- waiting for the terminal test window to get focus (up to 20 s)"
wait_focus termwin-focus "$term" || { echo "the terminal test window has no focus; aborting without sending input" >&2; exit 1; }
echo "  focused"
XDG_STATE_HOME="$tmp/state" "$bin/helper-linux" -config none -socket "$tmp/h.sock" -debug >"$tmp/helper.log" 2>&1 &
helper_pid=$!
sleep 1.5
# An engine registered with RegisterComponent does not appear in ibus list-engine (measured 2026-12-15); shown for information only
echo "y2-remote-commit in the engine list (after start, before screen sharing): $(listed)"
echo "gsettings sources (after start): $(gsettings get org.gnome.desktop.input-sources sources)"
"$bin/spike" keeptest -socket "$tmp/h.sock" -term-dir "$term" -win-dir "$win" -flag-dir "$tmp/flags" -clip-text "$clip_text" &
spike_pid=$!
while [[ ! -e $tmp/flags/cycle1.done ]]; do
  if ! kill -0 "$spike_pid" 2>/dev/null; then
    wait "$spike_pid" || status=$?
    spike_pid=
    echo "cycle 1 aborted" >&2
    exit 1
  fi
  sleep 0.2
done
echo "--- terminal test window record"
"$bin/spike" termwin-log -dir "$term"
stop_pid term_pid
e=$(engine)
if [[ $e == "$engine_before" ]]; then ok "after cycle 1, the engine is the original ($e)"; else ng "after cycle 1 the engine is $e (originally $engine_before)"; fi
clip_mid=$("$bin/spike" clipread)
echo "$clip_mid"
if [[ $clip_mid == "$clip_before" ]]; then ok "after cycle 1 (IBus method), the clipboard is unchanged"; else ng "the clipboard changed after cycle 1"; fi

echo "=== 2. Chrome test window"
"$bin/spike" testwin -dir "$win" -chrome "$chrome" &
win_pid=$!
echo "--- waiting for the Chrome test window to get focus (up to 20 s)"
wait_focus testwin-focus "$win" || { echo "the test window has no focus; aborting without sending input" >&2; exit 1; }
echo "  focused"
touch "$tmp/flags/next"
wait "$spike_pid" || status=$?
spike_pid=
echo "--- Chrome test window record"
"$bin/spike" testwin-log -dir "$win"
e=$(engine)
if [[ $e == "$engine_before" ]]; then ok "after cycle 2, the engine is the original ($e)"; else ng "after cycle 2 the engine is $e (originally $engine_before)"; fi

echo "=== 3. Exit helper-linux (closing the registered connection)"
kill -TERM "$helper_pid"
wait "$helper_pid" || true
helper_pid=
sleep 1.5
stop_pid win_pid
stop_pid sampler_pid
echo "--- helper-linux log (excerpt)"
grep -E "IBus|committed text|released|screen sharing|injection failed|WARN|ERROR|exited" "$tmp/helper.log" |
  sed -E 's/^time=[^ ]+T([0-9:.]+)([+-][0-9:]+|Z)/\1/' | cut -c1-220 || true
echo "--- input sources and IBus engine during the test (only changes)"
cat "$tmp/sampler.log"
echo "gsettings sources: $(gsettings get org.gnome.desktop.input-sources sources)"
echo "gsettings mru-sources: $(gsettings get org.gnome.desktop.input-sources mru-sources)"
engine_after=$(engine)
echo "IBus global engine: $engine_after (before the test: $engine_before)"
if [[ $engine_after == "$engine_before" ]]; then ok "after helper-linux exits, the engine is still the original"; else ng "the engine is not restored after the exit"; fi
if [[ ! -e $state ]]; then ok "no record file of the engine before switching is left"; else ng "a record file is left: $state"; fi
echo "y2-remote-commit in the engine list (after the exit): $(listed)"
clip_after=$("$bin/spike" clipread)
echo "$clip_after"
want="clipboard: sha256=$(printf '%s' "$clip_text" | sha256sum | cut -d' ' -f1) length=$(printf '%s' "$clip_text" | wc -c) bytes"
if [[ $clip_after == "$want" ]]; then
  ok "the clipboard was overwritten only by \"$clip_text\" sent with the clipboard method (no IBus-method string in it)"
else
  ng "the clipboard does not match the string sent with the clipboard method (expected: $want)"
fi
exit "$status"
