#!/usr/bin/env bash
# Phase 2b: enables GDM's headless session (gnome-headless-session@<user>.service).
# **Run as root** (sudo ./contrib/system/setup-headless-session.sh [--auto-resume] [user]). Safe to run any number of
# times (idempotent).
#
# What it does
#   1. checks the prerequisites (read-only): the unit gnome-headless-session@.service exists, GDM's polkit rules
#      (20-gdm.rules) allow creating sessions from that unit, and the Ubuntu session can run headless
#      (X-GDM-CanRunHeadless=true)
#   2. only with --auto-resume, installs the mechanism that resumes the headless session when the local session ends
#      (event-driven; decided 2026-12-15)
#      - /usr/local/libexec/y2-remote/headless-resume (a copy of contrib/system/headless-resume.sh; owned by root, 0755)
#      - /etc/systemd/system/y2-remote-headless-resume@.path (watches changes to /run/systemd/sessions)
#      - /etc/systemd/system/y2-remote-headless-resume@.service (a oneshot that decides and starts only when needed)
#      - systemctl enable --now y2-remote-headless-resume@<user>.path
#      While logged in locally it does nothing and logs nothing. Restart=always is not added to the headless session
#      unit
#   3. systemctl enable gnome-headless-session@<user>.service (started from graphical.target = automatically from
#      the next boot)
#   4. if the user has no graphical session (such as a local login on seat0), starts it right away.
#      If there is one, it is not started (GDM would refuse it as "a session already exists")
#
# Not changed: GDM settings (/etc/gdm3/custom.conf), gnome-remote-desktop (RDP), ufw, user settings.
# To undo, use contrib/system/teardown-headless-session.sh.
set -euo pipefail
repo=$(cd "$(dirname "$0")/../.." && pwd)

auto_resume=0
user=""
for a in "$@"; do
  case $a in
    --auto-resume) auto_resume=1 ;;
    -h | --help)
      sed -n '2,24p' "$0"
      exit 0
      ;;
    -*)
      echo "unknown option: $a" >&2
      exit 2
      ;;
    *) user=$a ;;
  esac
done
user=${user:-${SUDO_USER:-}}

if ((EUID != 0)); then
  echo "run as root (sudo $0 ${*:-})" >&2
  exit 1
fi
if [[ -z $user || $user == root ]]; then
  echo "specify the user who will use the headless session (e.g. sudo $0 --auto-resume alice)" >&2
  exit 2
fi
if ! id -u "$user" >/dev/null 2>&1 || [[ ! $user =~ ^[a-z_][a-z0-9_-]*$ ]]; then
  echo "user $user does not exist, or the name is unexpected" >&2
  exit 1
fi
unit="gnome-headless-session@$user.service"
resume_path="y2-remote-headless-resume@$user.path"
libexec=/usr/local/libexec/y2-remote/headless-resume
legacy_dropin="/etc/systemd/system/$unit.d/y2-remote.conf"

echo "=== 1. Checking prerequisites"
if ! systemctl cat gnome-headless-session@.service >/dev/null 2>&1; then
  echo "gnome-headless-session@.service not found (GDM 49 or later is required)" >&2
  exit 1
fi
echo "ok   gnome-headless-session@.service exists (GDM $(dpkg-query -W -f '${Version}' gdm3 2>/dev/null || echo unknown))"
if grep -q 'gnome-headless-session@' /usr/share/polkit-1/rules.d/20-gdm.rules 2>/dev/null; then
  echo "ok   GDM's polkit rules allow creating sessions from this unit"
else
  echo "FAIL GDM's polkit rules (/usr/share/polkit-1/rules.d/20-gdm.rules) do not allow the headless session" >&2
  exit 1
fi
if grep -qx 'X-GDM-CanRunHeadless=true' /usr/share/wayland-sessions/ubuntu.desktop 2>/dev/null; then
  echo "ok   the Ubuntu session can run headless (X-GDM-CanRunHeadless=true)"
else
  echo "FAIL /usr/share/wayland-sessions/ubuntu.desktop has no X-GDM-CanRunHeadless=true" >&2
  exit 1
fi

# root_only <path>: succeeds if only root can change the file or directory (following symbolic links)
root_only() {
  local uid mode
  read -r uid mode < <(stat -L -c '%u %a' "$1") || return 1
  ((uid == 0 && (8#$mode & 8#022) == 0))
}

# check_dirs <file>: succeeds if only root can change every existing directory above the file, both as written and with
# symbolic links resolved. root runs what is installed there, so nobody else may be able to exchange it
check_dirs() {
  local d
  for d in "$(dirname "$1")" "$(realpath -m "$(dirname "$1")")"; do
    while :; do
      if [[ -e $d ]] && ! root_only "$d"; then
        echo "FAIL $d must be owned by root and not writable by its group or others; not installing $1" >&2
        return 1
      fi
      [[ $d == / ]] && break
      d=$(dirname "$d")
    done
  done
}

# place <source> <destination> <mode>: installs it owned by root only when the content differs or others could change
# it. 0 if installed, 1 if the same
place() {
  check_dirs "$2" || exit 1
  if [[ -f $2 ]] && cmp -s "$1" "$2" && root_only "$2"; then
    echo "no change: $2"
    return 1
  fi
  # set -e has no effect here (place is called with || and &&)
  if ! install -D -o root -g root -m "$3" "$1" "$2" || ! cmp -s "$1" "$2"; then
    echo "FAIL cannot install $2; stopping" >&2
    exit 1
  fi
  echo "installed: $2"
}

echo "=== 2. Automatic resume when the local session ends (--auto-resume)"
reload=0
if [[ -f $legacy_dropin ]] && grep -q '^# y2-remote' "$legacy_dropin"; then
  # drop-in of the old method (Restart=always). Removed because the method changed to event-driven on 2026-12-15
  rm -f "$legacy_dropin"
  rmdir --ignore-fail-on-non-empty "$(dirname "$legacy_dropin")"
  echo "removed the drop-in of the old method: $legacy_dropin"
  reload=1
fi
if ((auto_resume)); then
  place "$repo/contrib/system/headless-resume.sh" "$libexec" 0755 || true
  place "$repo/contrib/system/systemd/y2-remote-headless-resume@.path" /etc/systemd/system/y2-remote-headless-resume@.path 0644 && reload=1
  place "$repo/contrib/system/systemd/y2-remote-headless-resume@.service" /etc/systemd/system/y2-remote-headless-resume@.service 0644 && reload=1
fi
((reload)) && systemctl daemon-reload
if ((auto_resume)); then
  if systemctl is-enabled --quiet "$resume_path" 2>/dev/null && systemctl is-active --quiet "$resume_path"; then
    echo "no change: $resume_path is enabled and running"
  else
    systemctl enable --now "$resume_path"
    echo "enabled: $resume_path"
  fi
elif systemctl is-enabled --quiet "$resume_path" 2>/dev/null; then
  echo "Note: run without --auto-resume, but the previously enabled $resume_path is kept (use teardown to remove it)"
else
  echo "not installed (after logging out locally, bring it back with sudo systemctl start $unit or a reboot)"
fi

echo "=== 3. Enabling"
if systemctl is-enabled --quiet "$unit" 2>/dev/null; then
  echo "no change: $unit is enabled"
else
  systemctl enable "$unit"
  echo "enabled: $unit (starts automatically from the next boot)"
fi

echo "=== 4. Starting"
graphical=()
for s in $(loginctl show-user "$user" -p Sessions --value 2>/dev/null); do
  t=$(loginctl show-session "$s" -p Type --value 2>/dev/null) || continue
  st=$(loginctl show-session "$s" -p State --value 2>/dev/null) || continue
  [[ $t =~ ^(wayland|x11|mir)$ && $st =~ ^(active|online)$ ]] && graphical+=("$s")
done
if systemctl is-active --quiet "$unit"; then
  echo "no change: $unit is running"
elif ((${#graphical[@]} > 0)); then
  echo "$user has a graphical session (${graphical[*]}), so it is not started."
  if ((auto_resume)); then
    echo "It starts automatically when you log out locally ($resume_path)."
  else
    echo "After logging out locally, run \"sudo systemctl start $unit\" or reboot."
  fi
else
  # if it stays failed after hitting the start limit, start requests are refused
  systemctl reset-failed "$unit" 2>/dev/null || true
  systemctl start "$unit"
  echo "started: $unit"
fi
echo
systemctl --no-pager --lines=5 status "$unit" || true
