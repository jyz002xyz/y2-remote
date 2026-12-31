#!/usr/bin/env bash
# Checks what happens to input when the connection is interrupted and comes back, in headless Chrome through a relay
# that drops packets (gateway/cmd/selftest-cdp/interrupt.go), with a gateway and a mock helper of its own: temporary
# directories as XDG_*, separate ports (18493/18494 by default). selftest-chrome.sh runs it beside its other checks; it
# also runs alone, in about a minute.
#
# Usage: ./scripts/selftest-interrupt.sh [time limit in seconds (default 180)]
#          [windows|low-trust|sound|autokbd|practice|terminal|reach]
# windows: the mock helper says that it is a Windows host (ports 18503/18504 by default); checks the shortcuts of the
# touch gestures there and what happens to text for a password field.
# low-trust: no interruptions; checks a gateway with -helper-trust low (ports 18513/18514 by default).
# sound: no interruptions; the mock helper has a tone, which the browser must hear, and a screen that takes the shape of
# the browser's window (ports 18523/18524 by default).
# autokbd: no interruptions; the mock helper has text fields, and the own keyboard comes and goes by itself (ports
# 18553/18554 by default).
# practice: no interruptions; does the exercises of the practice page, during which the gateway must see no connection
# (ports 18543/18544 by default).
# terminal: no interruptions; opens a terminal in the page (ports 18533/18534 by default), with the real service, tmux
# and /bin/sh. Its home directory is a temporary one, and scripts/lib/no-systemd stands in for systemd-run.
# reach: no interruptions; every control of the panel must be usable on many screens and with larger text (ports
# 18573/18574 by default). Y2_REACH_ONLY=REGEXP takes only some screens.
# Y2_SELFTEST_BIN=DIR uses the executables there instead of building them, Y2_SELFTEST_WEB=DIR another web directory.
# Y2_HUD_SHOTS=DIR keeps screenshots of the practice page, of the terminal or of the screens of "reach".
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init
secs=${1:-180}
port=${Y2_SELFTEST_INTERRUPT_PORT:-18493}
mock_args=() gw_args=() cdp_args=() interrupt=1 want_timeouts=1 # the one connection whose page does not answer
want_clients=0 # not counted
terminal=0 web=${Y2_SELFTEST_WEB:-web}
case ${2:-} in
  '') ;;
  windows)
    port=${Y2_SELFTEST_INTERRUPT_WINDOWS_PORT:-18503}
    mock_args=(-platform windows -input-scene normal -password-key F22) cdp_args=(-interrupt-windows) want_timeouts=0
    ;;
  low-trust)
    port=${Y2_SELFTEST_LOW_TRUST_PORT:-18513}
    gw_args=(-helper-trust low) cdp_args=(-clipboard-by-tap) interrupt=0 want_timeouts=0
    ;;
  sound)
    port=${Y2_SELFTEST_SOUND_PORT:-18523}
    mock_args=(-sound -fit-screen) cdp_args=(-sound -fit-screen) interrupt=0 want_timeouts=0
    ;;
  autokbd)
    port=${Y2_SELFTEST_AUTOKBD_PORT:-18553}
    mock_args=(-text-fields) cdp_args=(-auto-keyboard) interrupt=0 want_timeouts=0
    ;;
  practice)
    port=${Y2_SELFTEST_PRACTICE_PORT:-18543}
    cdp_args=(-practice ${Y2_HUD_SHOTS:+-hud-shots "$Y2_HUD_SHOTS"}) interrupt=0 want_timeouts=0 want_clients=2
    ;;
  terminal)
    port=${Y2_SELFTEST_TERMINAL_PORT:-18533}
    gw_args=(-shell) interrupt=0 want_timeouts=0 terminal=1
    if ! command -v tmux >/dev/null; then
      echo "tmux not found" >&2
      exit 1
    fi
    ;;
  reach)
    port=${Y2_SELFTEST_REACH_PORT:-18573}
    mock_args=(-sound -fit-screen -text-fields)
    cdp_args=(-reach -reach-only "${Y2_REACH_ONLY:-}" ${Y2_HUD_SHOTS:+-hud-shots "$Y2_HUD_SHOTS"}) interrupt=0 want_timeouts=0
    ;;
  *) echo "unknown variant $2" >&2; exit 2 ;;
esac

chrome=$(command -v google-chrome || command -v chromium || command -v chromium-browser || true)
if [[ -z $chrome ]]; then
  echo "Chrome/Chromium not found" >&2
  exit 1
fi

tmp=$(mktemp -d /tmp/y2-selftest-int.XXXXXX)
mkdir -m 700 "$tmp/run"
envs=(XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config" XDG_STATE_HOME="$tmp/state")
pids=()
# shellcheck disable=SC2329 # called from the trap
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  if [[ -S $tmp/run/y2-remote/terminal/tmux.sock ]]; then tmux -S "$tmp/run/y2-remote/terminal/tmux.sock" kill-server 2>/dev/null || true; fi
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
  CGO_ENABLED=0 go build -o "$bin/y2-remotectl" ./gateway/cmd/y2-remotectl
fi

if ((terminal)); then
  # No bus of the user, no service manager, and no settings of a shell: whether the desktop of whoever runs this is
  # locked does not matter, and nothing is shown there. No COLORTERM: a service does not have it either
  mkdir -m 700 "$tmp/home"
  : >"$tmp/home/.zshrc"
  env -u COLORTERM "${envs[@]}" HOME="$tmp/home" SHELL=/bin/sh ENV= PS1='$ ' PATH="$PWD/scripts/lib/no-systemd:$PATH" \
    DBUS_SESSION_BUS_ADDRESS=unix:path=/nonexistent DBUS_SYSTEM_BUS_ADDRESS=unix:path=/nonexistent \
    "$bin"/gateway shell-service -config none -shell -shell-when-locked -listen "127.0.0.1:$port" >"$tmp/shell.log" 2>&1 &
  pids+=($!)
  cdp_args+=(-terminal "env ${envs[*]} $bin/y2-remotectl shell allow selftest-interrupt" ${Y2_HUD_SHOTS:+-hud-shots "$Y2_HUD_SHOTS"})
fi

env "${envs[@]}" "$bin"/mockhelper "${mock_args[@]}" >"$tmp/mock.log" 2>&1 &
pids+=($!)
env "${envs[@]}" "$bin"/gateway -dev-selftest -config none -web "$web" -host-layout jp -listen "127.0.0.1:$port" -ice-port "$((port + 1))" -clipboard-rate 256KiB/s "${gw_args[@]}" >"$tmp/gateway.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 50); do
  curl -fsS -o /dev/null -H "Host: localhost:$port" "http://127.0.0.1:$port/" 2>/dev/null && break
  sleep 0.2
done
enroll_out=$(env "${envs[@]}" "$bin"/gateway enroll --admin --label selftest-interrupt)
url=$(grep -o "http://localhost:$port/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out")
url=${url/\#token=/#selftest\&video\&token=}

status=0
if ((interrupt)); then cdp_args+=(-interrupt "127.0.0.1:$((port + 1))" -interrupt-mock-log "$tmp/mock.log"); fi
"$bin"/selftest-cdp -chrome "$chrome" -url "$url" -video-only -lang en "${cdp_args[@]}" -timeout "${secs}s" || status=$?
n=$(grep -c '"reason":"input_resume_timeout"' "$tmp/state/y2-remote/audit.log" || true)
if ((status == 0 && n != want_timeouts)); then
  echo "  ✘ [interrupted] $n connections in the audit log with reason input_resume_timeout, want $want_timeouts" >&2
  status=1
fi
n=$(grep -c 'msg="client connected"' "$tmp/gateway.log" || true)
if ((status == 0 && want_clients && n != want_clients)); then
  echo "  ✘ [practice] the gateway saw $n connections, want $want_clients: before and after the practice" >&2
  status=1
fi
grep -E 'msg="(WebRTC connection state|input resumed)' "$tmp/gateway.log" | sed -E 's/^time=[^T]*T([^+ ]*)[^ ]* level=[A-Z]+ /    \1 /; s/ session=[^ ]*//' || true
if ((status != 0)); then
  echo "--- gateway log (interruptions)" >&2
  tail -n 40 "$tmp/gateway.log" >&2
  if ((terminal)); then
    echo "--- log of the service for terminals" >&2
    tail -n 20 "$tmp/shell.log" >&2
  fi
fi
exit "$status"
