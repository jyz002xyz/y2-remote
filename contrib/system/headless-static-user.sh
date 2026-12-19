#!/usr/bin/env bash
# Phase 2b, plan B (2026-12-15): runs gnome-headless-session@<user>.service not as a DynamicUser but as the dedicated
# system user y2-headless (primary group gdm), which cannot log in.
#
# Reason: Ubuntu's system bus (dbus-daemon) cannot resolve the temporary UID of a DynamicUser to a name and drops the
# connection right after authentication (gdm-new-session's "Failed: The connection is closed"). Details in
# contrib/system/README.md.
#
# What it changes (both undone with --restore)
#   1. the system user y2-headless (comment "y2-remote GDM headless session launcher"): primary group gdm, no other
#      groups, no home (/nonexistent), shell /usr/sbin/nologin, password locked (useradd --system default)
#   2. the drop-in /etc/systemd/system/gnome-headless-session@<user>.service.d/y2-remote-static-user.conf
#      DynamicUser=no, User=y2-headless, Group=gdm. The unit's sandbox settings are not changed (all are kept).
#      ProtectSystem=strict, ProtectHome, PrivateTmp and RemoveIPC, implied by DynamicUser=yes, are kept explicitly
#      (ProtectHome is set to yes, stronger than the implied read-only; gdm-new-session does not read the home)
# Not changed: GDM settings and polkit rules, dbus settings, the unit itself, other users' instances. It does not
# start anything either
#
# Usage: sudo ./contrib/system/headless-static-user.sh [--restore] [user]   (the user defaults to SUDO_USER)
set -euo pipefail

restore=0
if [[ ${1:-} == --restore ]]; then
  restore=1
  shift
fi
user=${1:-${SUDO_USER:-}}
if [[ $(id -u) != 0 ]]; then
  echo "run with sudo" >&2
  exit 1
fi
if [[ -z $user || ! $user =~ ^[a-z_][a-z0-9_-]*$ ]] || ! getent passwd "$user" >/dev/null; then
  echo "invalid user: '$user'" >&2
  exit 2
fi

svc_user=y2-headless
svc_home=/nonexistent
svc_shell=/usr/sbin/nologin
# comment field (GECOS). A colon, the /etc/passwd separator, cannot be used (useradd rejects it as "invalid comment";
# 2026-12-15)
svc_comment="y2-remote GDM headless session launcher"
# make sure the values written to passwd and group contain no separators (colon, newline) or control characters
for v in "$svc_user" "$svc_home" "$svc_shell" "$svc_comment" gdm; do
  if [[ $v == *[:[:cntrl:]]* ]]; then
    echo "FAIL a value contains characters that cannot be written to passwd or group (colon, newline, etc.): '$v'" >&2
    exit 1
  fi
done
unit="gnome-headless-session@$user.service"
dropin_dir="/etc/systemd/system/$unit.d"
dropin="$dropin_dir/y2-remote-static-user.conf"

if ((restore)); then
  echo "=== Restoring"
  changed=0
  if [[ -f $dropin ]]; then
    rm -f "$dropin"
    rmdir --ignore-fail-on-non-empty "$dropin_dir"
    echo "removed: $dropin"
    changed=1
  else
    echo "no change: $dropin does not exist"
  fi
  ((changed)) && systemctl daemon-reload
  if getent passwd "$svc_user" >/dev/null; then
    # make sure no instance still uses it (including other users' instances)
    others=$(grep -ls "^User=$svc_user$" /etc/systemd/system/gnome-headless-session@*.service.d/y2-remote-static-user.conf 2>/dev/null || true)
    if [[ -n $others ]]; then
      echo "Note: $svc_user is used by other instances, so it was kept: $others" >&2
    elif pgrep -u "$svc_user" >/dev/null; then
      echo "Note: processes of $svc_user are running, so it was not removed (stop them and run this again)" >&2
      exit 1
    else
      userdel "$svc_user"
      echo "removed: user $svc_user"
    fi
  else
    echo "no change: user $svc_user does not exist"
  fi
  systemctl reset-failed "$unit" 2>/dev/null || true
  echo "the unit is back to its original DynamicUser settings (on this machine it cannot be started that way)"
  exit 0
fi

echo "=== 1. Checking prerequisites"
if ! getent group gdm >/dev/null; then
  echo "FAIL the gdm group does not exist" >&2
  exit 1
fi
gdm_gid=$(getent group gdm | cut -d: -f3)
if ! grep -q 'gnome-headless-session@' /usr/share/polkit-1/rules.d/20-gdm.rules 2>/dev/null ||
  ! grep -q 'isInGroup("gdm")' /usr/share/polkit-1/rules.d/20-gdm.rules; then
  echo "FAIL GDM's polkit rules are not as expected (the gdm group, and permission by unit name)" >&2
  exit 1
fi
echo "ok   the gdm group ($gdm_gid) and GDM's polkit rules (gdm group + unit name gnome-headless-session@<user>.service)"

echo "=== 2. System user $svc_user"
if ent=$(getent passwd "$svc_user"); then
  IFS=: read -r _ _ uid gid _ home shell <<<"$ent"
  if [[ $gid != "$gdm_gid" || $shell != "$svc_shell" || $home != "$svc_home" ]] || ((uid >= 1000)); then
    echo "FAIL $svc_user already exists and is not as expected ($ent); check it by hand" >&2
    exit 1
  fi
  echo "no change: $ent"
else
  useradd --system --gid gdm --no-create-home --home-dir "$svc_home" --shell "$svc_shell" \
    --comment "$svc_comment" "$svc_user"
  echo "created: $(getent passwd "$svc_user")"
fi
# only the primary group gdm (no supplementary groups), password locked
groups_of=$(id -nG "$svc_user")
if [[ $groups_of != gdm ]]; then
  echo "FAIL the groups of $svc_user are not just gdm: $groups_of" >&2
  exit 1
fi
pw=$(getent shadow "$svc_user" | cut -d: -f2)
if [[ $pw != '!'* && $pw != '*'* ]]; then
  echo "FAIL the password of $svc_user is not locked" >&2
  exit 1
fi
echo "ok   groups: gdm only, password locked (${pw:0:1}), no login shell"

echo "=== 3. Drop-in"
want=$(
  cat <<EOF
# y2-remote (phase 2b, plan B, 2026-12-15): put here by contrib/system/headless-static-user.sh; removed with --restore.
# Ubuntu's dbus-daemon cannot resolve the temporary UID of a DynamicUser and drops the connection to the system bus,
# so run it as a dedicated system user that cannot log in. The unit's sandbox settings stay as in the unit itself.
[Service]
DynamicUser=no
User=$svc_user
Group=gdm
# implied by DynamicUser=yes (ProtectHome is made stronger than the implied read-only)
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
RemoveIPC=yes
EOF
)
if [[ -f $dropin ]] && [[ $(cat "$dropin") == "$want" ]]; then
  echo "no change: $dropin"
else
  install -d -m 0755 "$dropin_dir"
  printf '%s\n' "$want" >"$dropin.tmp"
  chmod 0644 "$dropin.tmp"
  mv "$dropin.tmp" "$dropin"
  echo "installed: $dropin"
  systemctl daemon-reload
fi

echo "=== 4. Checking (not starting)"
systemctl show "$unit" -p DynamicUser -p User -p Group -p ProtectSystem -p ProtectHome -p PrivateTmp -p RemoveIPC \
  -p PrivateNetwork -p RestrictAddressFamilies -p SystemCallFilter -p NoNewPrivileges -p CapabilityBoundingSet |
  cut -c1-120
systemctl reset-failed "$unit" 2>/dev/null || true
echo
echo "To start it (when there is no local session): sudo systemctl start $unit"
echo "(or sudo ./contrib/system/setup-headless-session.sh --auto-resume $user)"
