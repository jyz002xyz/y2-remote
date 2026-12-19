#!/usr/bin/env bash
# Checks that the selftest's temporary headless Chrome profiles are not left behind, however it ends (2026-12-19).
#
# Running selftest-cdp directly (it does not connect to a gateway; it is told to open an unreachable URL):
#   1. timeout  2. failure (the main Chrome process dies midway)  3. SIGINT (Ctrl+C)  4. SIGTERM
#   5. selftest-cdp killed (SIGKILL): the main Chrome process goes down with it. Leftover child processes and profiles
#      are cleaned up by the caller's trap (scripts/selftest-*.sh); here the same cleanup is done and checked
# Running scripts/selftest-chrome.sh:
#   6. Ctrl+C midway (SIGINT to the process group)  7. selftest-cdp SIGKILLed midway (the script ends with a failure)
# In every case the profile directory is empty (or absent) and no Chrome process uses a profile there.
# For 6 and 7, the script's temporary directory (including the gateway and the mock helper) must be gone as well.
#
# Usage: ./scripts/test-selftest-cleanup.sh
# shellcheck disable=SC2015 # ok always succeeds, so A && ok || ng is the same as if
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init
chrome=$(command -v google-chrome || command -v chromium || command -v chromium-browser || true)
[[ -n $chrome ]] || { echo "Chrome/Chromium not found" >&2; exit 1; }

work=$(mktemp -d /tmp/y2-cleanuptest.XXXXXX)
trap 'pkill -KILL -f -- "--user-data-dir=$work/" 2>/dev/null || true; rm -rf "$work"' EXIT
y2_sandbox_guard "$work"
CGO_ENABLED=0 go build -o "$work/selftest-cdp" ./gateway/cmd/selftest-cdp
status=0
ok() { echo "  ok   $1"; }
ng() {
  echo "  FAIL $1" >&2
  status=1
}

# The directory $1 is empty (or absent) and no Chrome uses a profile under it
check_clean() {
  local root=$1 name=$2 n procs
  for _ in $(seq 1 30); do
    procs=$(pgrep -f -- "--user-data-dir=$root/" || true)
    [[ -z $procs ]] && break
    sleep 0.2
  done
  n=$({ find "$root" -mindepth 1 2>/dev/null || true; } | wc -l)
  if [[ -n $procs ]]; then
    ng "$name: Chrome processes are left ($(wc -w <<<"$procs"))"
  elif ((n > 0)); then
    ng "$name: temporary profiles are left ($(find "$root" -mindepth 1 -maxdepth 1 | head -3 | tr '\n' ' '))"
  else
    ok "$name: no temporary profile and no Chrome process left"
  fi
}

# Wait until a profile is created and Chrome starts running
wait_profile() {
  local root=$1
  for _ in $(seq 1 100); do
    if compgen -G "$root/profile-*/DevToolsActivePort" >/dev/null; then return 0; fi
    sleep 0.1
  done
  return 1
}

unreachable=http://127.0.0.1:9/#selftest

echo "=== 1. Timeout"
root=$work/r1
Y2_SELFTEST_PROFILE_ROOT=$root "$work/selftest-cdp" -chrome "$chrome" -url "$unreachable" -timeout 4s >"$work/1.log" 2>&1 && ng "must not succeed" || true
# selftest-cdp ends with a "result: FAILED: ..." line
grep -q '^result: FAILED' "$work/1.log" && ok "failed on the timeout" || ng "the timeout did not end in a failure"
check_clean "$root" "timeout"

echo "=== 2. Failure (the main Chrome process dies midway)"
root=$work/r2
Y2_SELFTEST_PROFILE_ROOT=$root "$work/selftest-cdp" -chrome "$chrome" -url "$unreachable" -timeout 8s >"$work/2.log" 2>&1 &
p=$!
wait_profile "$root" || ng "Chrome does not start"
main=$(pgrep -o -f -- "--user-data-dir=$root/" || true)
[[ -n $main ]] && kill -KILL "$main"
wait "$p" && ng "must not succeed" || true
ok "after the main Chrome process was killed, selftest-cdp ended with a failure"
check_clean "$root" "failure"

for sig in INT TERM; do
  echo "=== $([[ $sig == INT ]] && echo 3 || echo 4). SIG$sig"
  root=$work/r-$sig
  Y2_SELFTEST_PROFILE_ROOT=$root "$work/selftest-cdp" -chrome "$chrome" -url "$unreachable" -timeout 30s >"$work/$sig.log" 2>&1 &
  p=$!
  wait_profile "$root" || ng "Chrome does not start"
  t0=$(date +%s.%N)
  kill -"$sig" "$p"
  wait "$p" && ng "must not succeed" || true
  awk -v a="$t0" -v b="$(date +%s.%N)" -v s="$sig" 'BEGIN { printf "  %.1f s from SIG%s to exit\n", b - a, s }'
  check_clean "$root" "SIG$sig"
done

echo "=== 5. selftest-cdp killed (SIGKILL)"
root=$work/r5
Y2_SELFTEST_PROFILE_ROOT=$root "$work/selftest-cdp" -chrome "$chrome" -url "$unreachable" -timeout 30s >"$work/5.log" 2>&1 &
p=$!
wait_profile "$root" || ng "Chrome does not start"
kill -KILL "$p"
wait "$p" 2>/dev/null || true
sleep 0.5
left=$({ find "$root" -mindepth 1 -maxdepth 1 2>/dev/null || true; } | wc -l)
echo "  right after the kill: $left profile(s) (selftest-cdp cannot clean up; the caller's trap does)"
# The same cleanup as the trap in scripts/selftest-*.sh
pkill -KILL -f -- "--user-data-dir=$root/" 2>/dev/null || true
rm -rf "$root"
check_clean "$root" "SIGKILL (after the caller's cleanup)"

# scripts/selftest-chrome.sh: the profiles are inside the script's temporary directory (/tmp/y2-selftest.XXXXXX)
newest_tmp() { find /tmp -maxdepth 1 -name 'y2-selftest.*' -newer "$work/selftest-cdp" -type d 2>/dev/null; }
run_script_and() {
  local what=$1
  # Run on other ports (so as not to overlap other selftests or the resident gateway)
  setsid env Y2_SELFTEST_PORT=18543 Y2_SELFTEST_TLS_PORT=18553 Y2_SELFTEST_IDLE_PORT=18563 \
    ./scripts/selftest-chrome.sh 60 >"$work/script-$what.log" 2>&1 &
  local sp=$! d=""
  for _ in $(seq 1 600); do
    d=$(newest_tmp | head -1)
    if [[ -n $d ]] && compgen -G "$d/chrome/profile-*/DevToolsActivePort" >/dev/null; then break; fi
    sleep 0.1
  done
  [[ -n $d ]] || { ng "$what: the script's temporary directory is not found"; return; }
  sleep 2
  if [[ $what == ctrl-c ]]; then
    kill -INT -- -"$sp" # like Ctrl+C in a terminal, send it to the whole process group
  else
    kill -KILL "$(pgrep -f -- "$d/bin/selftest-cdp -chrome" | head -1)"
  fi
  wait "$sp" && ng "$what: must not succeed" || true
  for _ in $(seq 1 50); do [[ -d $d ]] || break; sleep 0.2; done
  if [[ -d $d ]]; then
    ng "$what: the script's temporary directory is left ($d)"
  else
    ok "$what: the script's temporary directory (including the profiles and the gateway's state) is gone"
  fi
  check_clean "$d/chrome" "$what"
  if pgrep -f -- "$d/bin/" >/dev/null; then
    ng "$what: the script's gateway or mock helper is left running"
  else
    ok "$what: the script's gateway and mock helper are not left running"
  fi
}
echo "=== 6. Ctrl+C in the middle of selftest-chrome.sh"
run_script_and ctrl-c
echo "=== 7. SIGKILL to selftest-cdp in the middle of selftest-chrome.sh"
run_script_and kill-cdp

if pgrep -f -- '--user-data-dir=/tmp/y2-selftest-chrome-' >/dev/null || compgen -G '/tmp/y2-selftest-chrome-*' >/dev/null; then
  ng "profiles or processes exist in the old location (/tmp/y2-selftest-chrome-*)"
fi
((status == 0)) && echo "result: OK" || echo "result: FAILED"
exit "$status"
