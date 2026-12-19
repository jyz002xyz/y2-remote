#!/usr/bin/env bash
# Exits 0 if this user's graphical sessions are only seatless sessions (GDM headless sessions), and 1 otherwise
# (read only). Used by the ExecCondition of deploy/systemd-user/y2-remote-helper.service
# (on 1, helper-linux is not started, so that it does not start in the local seat0 session; decided 2026-12-15).
# Counted are sessions of type wayland, x11 or mir in state active or online (closing is not counted).
# -v prints the reasons. Override for tests: LOGINCTL (contrib/system/test-headless-resume.sh)
set -uo pipefail
LOGINCTL=${LOGINCTL:-loginctl}
verbose=0
[[ ${1:-} == -v ]] && verbose=1
user=$(id -un)
headless=0
seated=0
for sid in $($LOGINCTL show-user "$user" -p Sessions --value 2>/dev/null); do
  type=$($LOGINCTL show-session "$sid" -p Type --value 2>/dev/null) || continue
  case $type in wayland | x11 | mir) ;; *) continue ;; esac
  case $($LOGINCTL show-session "$sid" -p State --value 2>/dev/null) in active | online) ;; *) continue ;; esac
  seat=$($LOGINCTL show-session "$sid" -p Seat --value 2>/dev/null)
  if [[ -z $seat ]]; then
    headless=1
    ((verbose)) && echo "session $sid: no seat ($type)"
  else
    seated=1
    ((verbose)) && echo "session $sid: $seat ($type)"
  fi
done
if ((headless && !seated)); then
  ((verbose)) && echo "-> headless session (helper-linux is started)"
  exit 0
fi
((verbose)) && echo "-> not a headless session (helper-linux is not started)"
exit 1
