#!/usr/bin/env bash
# Phase 2b: undoes what contrib/system/setup-headless-session.sh installed.
# **Run as root** (sudo ./contrib/system/teardown-headless-session.sh [--keep-running] [user]). Safe to run any
# number of times (idempotent).
#
# What it does
#   1. removes the automatic resume mechanism: disable --now y2-remote-headless-resume@<user>.path and stop the check
#      service. If no other user's instance is enabled, removes /etc/systemd/system/y2-remote-headless-resume@.{path,service},
#      /usr/local/libexec/y2-remote/headless-resume and /run/y2-remote-headless-resume
#   2. systemctl disable gnome-headless-session@<user>.service (it no longer starts from the next boot)
#   3. unless --keep-running is given, stops the unit. **A running headless session is terminated**
#      (unsaved work is lost)
#   4. removes the drop-in of the old method (Restart=always) if present. systemctl daemon-reload if anything changed
#
# GDM, gnome-remote-desktop, ufw and user settings are not touched (setup does not touch them either).
set -euo pipefail

keep=0
user=""
for a in "$@"; do
  case $a in
    --keep-running) keep=1 ;;
    -h | --help)
      sed -n '2,15p' "$0"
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
if [[ -z $user || $user == root || ! $user =~ ^[a-z_][a-z0-9_-]*$ ]]; then
  echo "specify the user (e.g. sudo $0 alice)" >&2
  exit 2
fi
unit="gnome-headless-session@$user.service"
resume_path="y2-remote-headless-resume@$user.path"
resume_svc="y2-remote-headless-resume@$user.service"
legacy_dropin="/etc/systemd/system/$unit.d/y2-remote.conf"
reload=0

echo "=== 1. Automatic resume mechanism"
# stop it first (so that stopping the headless session does not trigger a resume)
if systemctl is-enabled --quiet "$resume_path" 2>/dev/null || systemctl is-active --quiet "$resume_path" 2>/dev/null; then
  systemctl disable --now "$resume_path"
  echo "disabled and stopped: $resume_path"
else
  echo "no change: $resume_path is disabled"
fi
systemctl stop "$resume_svc" 2>/dev/null || true
others=$(systemctl list-unit-files --no-legend 'y2-remote-headless-resume@*.path' 2>/dev/null | awk '$2 == "enabled"' | wc -l)
if ((others == 0)); then
  for f in /etc/systemd/system/y2-remote-headless-resume@.path /etc/systemd/system/y2-remote-headless-resume@.service; do
    if [[ -f $f ]]; then
      rm -f "$f"
      echo "removed: $f"
      reload=1
    fi
  done
  if [[ -f /usr/local/libexec/y2-remote/headless-resume ]]; then
    rm -f /usr/local/libexec/y2-remote/headless-resume
    rmdir --ignore-fail-on-non-empty /usr/local/libexec/y2-remote
    echo "removed: /usr/local/libexec/y2-remote/headless-resume"
  fi
  rm -rf /run/y2-remote-headless-resume
else
  echo "another user's instance is enabled, so the shared files were kept"
fi

echo "=== 2-3. Headless session"
if systemctl is-enabled --quiet "$unit" 2>/dev/null; then
  systemctl disable "$unit"
  echo "disabled: $unit"
else
  echo "no change: $unit is disabled"
fi
if ((keep)); then
  echo "not stopping (--keep-running). If running, it continues until the next boot or sudo systemctl stop $unit"
elif [[ $(systemctl show "$unit" -p ActiveState --value) =~ ^(active|activating|reloading)$ ]]; then
  systemctl stop "$unit"
  echo "stopped: $unit (the headless session has ended)"
else
  echo "no change: $unit is stopped"
fi

echo "=== 4. Drop-in of the old method"
if [[ -f $legacy_dropin ]]; then
  if grep -q '^# y2-remote' "$legacy_dropin"; then
    rm -f "$legacy_dropin"
    rmdir --ignore-fail-on-non-empty "$(dirname "$legacy_dropin")"
    echo "removed: $legacy_dropin"
    reload=1
  else
    echo "Note: $legacy_dropin was not put there by y2-remote, so it was kept" >&2
  fi
else
  echo "no change: not present"
fi
((reload)) && systemctl daemon-reload
systemctl reset-failed "$unit" "$resume_svc" 2>/dev/null || true
