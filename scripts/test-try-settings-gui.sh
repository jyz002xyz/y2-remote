#!/usr/bin/env bash
# Tests of scripts/try-settings-gui.sh (without a display, up to just before the GUI opens).
#   1. --no-gui: the temporary gateway starts, the CLI commands are printed, the CLI reads the status, and it cleans up
#   2. Ctrl+C (SIGINT) also stops the temporary gateway and removes the temporary directory
#   3. Without a display, it does not open the GUI, prints the reason and cleans up
#   4. If a temporary path overlaps a resident gateway path, it stops before starting anything
#   5. If a port is taken, it stops
#   6. The resident gateway's admin socket and configuration file are unchanged (compared with stat only, never opened)
# The script runs with LANG=C.UTF-8 so that its (English) output can be checked.
# Usage: ./scripts/test-try-settings-gui.sh   (ports 18820-18841 by default; Y2_TEST_TRY_PORT)
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init
port=${Y2_TEST_TRY_PORT:-18820}
work=$(mktemp -d)
y2_sandbox_guard "$work"
pids=()
# shellcheck disable=SC2329 # called from the trap
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT
fail() {
  echo "NG: $*" >&2
  exit 1
}
ok() { echo "OK: $*"; }

real_admin=${XDG_RUNTIME_DIR:+$XDG_RUNTIME_DIR/y2-remote/admin.sock}
real_admin=${real_admin:-$HOME/.y2-remote/admin.sock}
real_conf=${XDG_CONFIG_HOME:-$HOME/.config}/y2-remote/gateway.conf
snap() { for f in "$real_admin" "$real_conf"; do stat -c '%n %i %Y %s' "$f" 2>/dev/null || echo "$f missing"; done; }
before=$(snap)
try=./scripts/try-settings-gui.sh
# The script and the CLI it runs print English with this environment
lang_en=(-u LANGUAGE -u LC_ALL -u LC_MESSAGES LANG=C.UTF-8)
tmpdir_of() { grep -o 'Temporary directory: .*' "$1" | sed 's/^Temporary directory: *//'; }

# 1. --no-gui
env "${lang_en[@]}" Y2_TRY_PORT="$port" "$try" --no-gui >"$work/1.out" 2>&1 || { cat "$work/1.out" >&2; fail "--no-gui failed"; }
grep -q 'Started the temporary gateway' "$work/1.out" || fail "the start is not reported"
grep -q "/bin/ctl status" "$work/1.out" || fail "the CLI commands are not printed"
grep -q 'Gateway: running' "$work/1.out" || fail "the CLI did not read the status"
grep -q "URL: http://localhost:$port" "$work/1.out" || fail "not the temporary gateway's URL"
d=$(tmpdir_of "$work/1.out")
[[ -n $d && ! -e $d ]] || fail "the temporary directory was left behind ($d)"
(exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null && fail "the temporary gateway is still running"
ok "--no-gui: temporary gateway started, CLI commands printed, status read with the CLI, cleaned up"

# 2. Ctrl+C
env "${lang_en[@]}" Y2_TRY_PORT="$port" Y2_TRY_HOLD=1 setsid "$try" --no-gui >"$work/2.out" 2>&1 &
tp=$!
pids+=("$tp")
for _ in $(seq 1 300); do grep -q 'Y2_TRY_HOLD' "$work/2.out" && break; sleep 0.1; done
grep -q 'Y2_TRY_HOLD' "$work/2.out" || { cat "$work/2.out" >&2; fail "does not start waiting"; }
d=$(tmpdir_of "$work/2.out")
[[ -d $d ]] || fail "the temporary directory does not exist"
kill -INT -- "-$tp"
for _ in $(seq 1 100); do kill -0 "$tp" 2>/dev/null || break; sleep 0.1; done
kill -0 "$tp" 2>/dev/null && fail "Ctrl+C does not end it"
[[ ! -e $d ]] || fail "the temporary directory was left behind after Ctrl+C"
(exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null && fail "the temporary gateway was left running after Ctrl+C"
grep -q 'Stopped the temporary gateway and removed the temporary directory' "$work/2.out" || fail "the cleanup is not reported"
ok "Ctrl+C (SIGINT) stops the temporary gateway and removes the temporary directory"

# 3. No display
set +e
env -u WAYLAND_DISPLAY -u DISPLAY "${lang_en[@]}" Y2_TRY_PORT="$port" "$try" >"$work/3.out" 2>&1
c=$?
set -e
if [[ $c != 1 ]] || ! grep -qE 'No display \(WAYLAND_DISPLAY, DISPLAY\)|Python bindings are missing' "$work/3.out"; then
  cat "$work/3.out" >&2
  fail "handling without a display ($c)"
fi
grep -q 'Started the temporary gateway' "$work/3.out" || fail "did not get as far as just before the GUI"
d=$(tmpdir_of "$work/3.out")
[[ ! -e $d ]] || fail "the temporary directory was left behind"
ok "without a display, it gets as far as just before the GUI, prints the reason and cleans up"

# 4. Overlapping paths
set +e
env "${lang_en[@]}" Y2_TRY_SELFTEST_COLLIDE=1 Y2_TRY_PORT="$port" "$try" --no-gui >"$work/4.out" 2>&1
c=$?
set -e
if [[ $c != 1 ]] || ! grep -q 'test-sandbox: refusing to use' "$work/4.out"; then
  cat "$work/4.out" >&2
  fail "does not stop although the paths overlap ($c)"
fi
grep -q 'Building' "$work/4.out" && fail "built before checking the paths"
ok "if a temporary path overlaps a resident gateway path, it stops before starting anything"

# 5. Port taken
python3 -c 'import socket,sys,time
s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen(); time.sleep(60)' $((port + 20)) &
pids+=($!)
sleep 0.3
set +e
env "${lang_en[@]}" Y2_TRY_PORT=$((port + 20)) "$try" --no-gui >"$work/5.out" 2>&1
c=$?
set -e
if [[ $c != 1 ]] || ! grep -q 'aborting: port' "$work/5.out"; then
  cat "$work/5.out" >&2
  fail "does not stop on a taken port ($c)"
fi
ok "if a port is taken, it stops"

# 6. Resident files
[[ $(snap) == "$before" ]] || fail "the resident gateway's admin socket or configuration file changed"
ok "the resident gateway's admin socket and configuration file are unchanged"
echo "try-settings-gui.sh tests: all OK"
