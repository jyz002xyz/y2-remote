#!/usr/bin/env bash
# Phase 2b: resumes GDM's headless session when the local session ends (event-driven; decided 2026-12-15).
#
# setup-headless-session.sh --auto-resume copies this to /usr/local/libexec/y2-remote/headless-resume (owned by
# root), and it is called from y2-remote-headless-resume@<user>.service (oneshot). That service is started by
# y2-remote-headless-resume@<user>.path on changes to /run/systemd/sessions (which logind updates on every login and
# logout).
#
# Decision (gnome-headless-session@<user>.service is started only when all of these hold; otherwise it exits
# successfully without doing anything)
#   1. the unit is enabled. It is not resumed after teardown or a manual disable
#   2. the unit is not running (not active, activating, reloading or deactivating)
#   3. the user has no graphical (wayland, x11, mir) session in state active or online
#      (the same condition under which GDM refuses CreateUserDisplay; find_graphical_sessions in gdm-common.c).
#      Sessions in the middle of logging out (closing) are not counted (if user processes remain, a session can stay
#      in closing and never go away. If GDM refuses while a session is closing, the retries in "start and verify"
#      below pick it up)
#   4. fewer than 3 starts in the last 10 minutes (stops the repetition when the headless session keeps crashing)
#
# Start and verify (added after the failure on the first logout on 2026-12-15)
#   Right after a logout (until the local session goes away from closing), GDM refuses to start, and gdm-new-session
#   fails immediately ("Failed: The connection is closed", exit code 70). The unit's Restart=on-failure retries every
#   100 ms, so within a second it hits systemd's start limit (5 in 10 seconds), and later start requests are refused.
#   Therefore, if the unit is failed, reset-failed is run before starting it, and VERIFY seconds later it is checked
#   to be active. If it is not active, wait RETRY_WAIT seconds each time and try up to ATTEMPTS times in total. One
#   start record (4.) per invocation
#
# To prevent double starts, everything from the decision to the start is serialized with flock. Changes come in quick
# succession (several updates during a logout, etc.), so wait SETTLE seconds before deciding (changes during the wait
# are included in the decision after it).
# A start is logged at notice and problems at err (written to standard error with <5> / <3> prefixes. The unit
# interprets them with SyslogLevelPrefix, and LogLevelMax=notice keeps the normal logs out when nothing was done).
#
# Usage: headless-resume <user>
# Overrides for tests (contrib/system/test-headless-resume.sh): LOGINCTL, SYSTEMCTL, STATE_DIR, SETTLE, VERIFY,
# RETRY_WAIT, NOW. Ignored without Y2_RESUME_TEST=1, and always as root (which the service runs it as)
set -uo pipefail
[[ ${Y2_RESUME_TEST:-} == 1 && $EUID != 0 ]] || unset LOGINCTL SYSTEMCTL STATE_DIR SETTLE VERIFY RETRY_WAIT NOW

user=${1:-}
LOGINCTL=${LOGINCTL:-loginctl}
SYSTEMCTL=${SYSTEMCTL:-systemctl}
STATE_DIR=${STATE_DIR:-/run/y2-remote-headless-resume}
SETTLE=${SETTLE:-2}
VERIFY=${VERIFY:-3}         # seconds from starting until checking that it is active
RETRY_WAIT=${RETRY_WAIT:-3} # seconds to wait before the next attempt when it could not be started
ATTEMPTS=3
WINDOW=600 # seconds
MAX_STARTS=3

notice() { echo "<5>$*" >&2; }
err() { echo "<3>$*" >&2; }

if [[ -z $user || ! $user =~ ^[a-z_][a-z0-9_-]*[$]?$ ]]; then
  err "invalid user name: '$user'"
  exit 2
fi
unit="gnome-headless-session@$user.service"
mkdir -p "$STATE_DIR" || {
  err "cannot create state directory: $STATE_DIR"
  exit 1
}
exec 9>"$STATE_DIR/$user.lock"
flock 9

sleep "$SETTLE"

# 1. enabled?
$SYSTEMCTL is-enabled --quiet "$unit" 2>/dev/null || exit 0
# 2. not running?
case $($SYSTEMCTL show "$unit" -p ActiveState --value 2>/dev/null) in
  active | activating | reloading | deactivating) exit 0 ;;
esac
# 3. no graphical session?
for sid in $($LOGINCTL show-user "$user" -p Sessions --value 2>/dev/null); do
  type=$($LOGINCTL show-session "$sid" -p Type --value 2>/dev/null) || continue
  state=$($LOGINCTL show-session "$sid" -p State --value 2>/dev/null) || continue
  case $type in wayland | x11 | mir) ;; *) continue ;; esac
  case $state in active | online) exit 0 ;; esac
done
# 4. repetition limit
now=${NOW:-$(date +%s)}
hist="$STATE_DIR/$user.starts"
recent=()
if [[ -f $hist ]]; then
  while read -r t; do
    [[ $t =~ ^[0-9]+$ ]] && ((now - t < WINDOW)) && recent+=("$t")
  done <"$hist"
fi
if ((${#recent[@]} >= MAX_STARTS)); then
  err "the headless session was started ${#recent[@]} times in the last $((WINDOW / 60)) minutes; holding off automatic resume (find the cause, then run sudo systemctl start $unit)"
  exit 0
fi
printf '%s\n' "${recent[@]}" "$now" | grep -E '^[0-9]+$' >"$hist.tmp" && mv "$hist.tmp" "$hist"

state() { $SYSTEMCTL show "$unit" -p ActiveState --value 2>/dev/null; }
for ((i = 1; i <= ATTEMPTS; i++)); do
  if ((i > 1)); then
    sleep "$RETRY_WAIT"
  fi
  # if it stays failed after hitting the start limit, start requests are refused
  [[ $(state) == failed ]] && $SYSTEMCTL reset-failed "$unit" 2>/dev/null
  $SYSTEMCTL start "$unit" 2>/dev/null
  sleep "$VERIFY"
  st=$(state)
  if [[ $st == active ]]; then
    notice "started the headless session ($unit) because there is no local graphical session (attempt $i)"
    exit 0
  fi
done
err "could not start the headless session ($unit) (tried $ATTEMPTS times; last state: $st)"
exit 1
