#!/usr/bin/env bash
# Phase 2b: disables the system RDP (gnome-remote-desktop remote login, 3389/tcp) (decided 2026-12-15).
# **Run as root** (sudo ./contrib/system/disable-system-rdp.sh [--clear-credentials | --restore]). Safe to run any
# number of times (idempotent).
# **Run it only after confirming that the headless session works from y2-remote.**
#
# Reason: when the same user logs in over RDP, GDM hands the connection over to y2-remote's headless session, so a
# password-authenticated entry point would remain. Leave only y2-remote, whose entry point is protected by passkeys.
#
#   Disabling: grdctl --system rdp disable (turns off the RDP enabled setting; credentials and certificate settings
#           are kept), systemctl disable --now gnome-remote-desktop.service
#   --clear-credentials (added 2026-12-15): in addition to the above, removes the stored RDP user name and password
#           with grdctl --system rdp clear-credentials (without a TPM they are stored in a GKeyFile file).
#           Also succeeds if they are already gone. The confirmation uses grdctl --system status
#           (--show-credentials is not used). The TLS certificate and key remain (grdctl has no command to remove them)
#   --restore: systemctl enable --now gnome-remote-desktop.service, grdctl --system rdp enable (undo).
#           **Removed credentials do not come back.** If there are no credentials, the steps to set them again are
#           shown (sudo grdctl --system rdp set-credentials <user>; the password is entered interactively, never as
#           an argument)
#
# Every mode ends with systemctl daemon-reload (added 2026-12-15). grdctl's helper program changes unit registrations
# over D-Bus but does not reload, so systemctl keeps warning that "daemon-reload is needed" (docs/ARCHITECTURE.md).
# daemon-reload only re-reads the configuration; running services and sessions are not restarted.
#
# The user-side gnome-remote-desktop (screen sharing, headless) is not touched (both stay disabled). ufw is not
# touched either.
set -euo pipefail
svc=gnome-remote-desktop.service

if ((EUID != 0)); then
  echo "run as root (sudo $0 ${*:-})" >&2
  exit 1
fi
command -v grdctl >/dev/null || { echo "grdctl not found (gnome-remote-desktop is not installed)" >&2; exit 1; }

listening() { ss -ltnH 'sport = :3389' 2>/dev/null | grep -q .; }

# whether credentials exist (stored if the Username / Password lines of grdctl --system status show "(hidden)".
# --show-credentials is not used, so the contents are never shown). This relies on grdctl's output format, so it
# returns unknown when it cannot tell
credentials_state() {
  local out
  out=$(grdctl --system status 2>/dev/null) || { echo unknown; return; }
  if grep -Eq '^[[:space:]]*(Username|Password):[[:space:]]*\(hidden\)' <<<"$out"; then
    echo present
  elif grep -Eq '^[[:space:]]*(Username|Password):' <<<"$out"; then
    echo absent
  else
    echo unknown
  fi
}

show_status() { grdctl --system status 2>&1 | sed 's/^/  /' || true; }

reconfigure_hint() {
  cat <<'EOT'
To set the credentials again (only if you log in over RDP):
  sudo grdctl --system rdp set-credentials <user>   (enter the password interactively; as an argument it would stay in the shell history)
  sudo grdctl --system status                        (Username and Password become (hidden))
  or enter them in GNOME Settings > System > Remote Desktop > Remote Login
EOT
}

case ${1:-} in
  "" | --clear-credentials)
    # grdctl's rdp disable just sets the same state even if already disabled, so run it every time (do not rely on
    # the format of the status output)
    grdctl --system rdp disable
    echo "disabled RDP (grdctl --system rdp disable)"
    if systemctl is-enabled --quiet "$svc" 2>/dev/null || systemctl is-active --quiet "$svc"; then
      systemctl disable --now "$svc"
      echo "stopped and disabled: $svc"
    else
      echo "no change: $svc is disabled and stopped"
    fi
    if [[ ${1:-} == --clear-credentials ]]; then
      before=$(credentials_state)
      # even if grdctl returns failure because they are already gone, decide by the state afterwards
      if grdctl --system rdp clear-credentials; then
        echo "removed the credentials (grdctl --system rdp clear-credentials; before: $before)"
      else
        echo "grdctl --system rdp clear-credentials returned failure (before: $before); checking the state"
      fi
      after=$(credentials_state)
      case $after in
        absent) echo "ok   no RDP credentials are stored" ;;
        present) echo "FAIL RDP credentials are still stored" >&2; exit 1 ;;
        *) echo "Note: cannot tell from the grdctl --system status output whether credentials exist; check the output below" ;;
      esac
    fi
    sleep 1
    show_status
    if listening; then echo "FAIL 3389/tcp is still listening" >&2; exit 1; fi
    echo "ok   3389/tcp is not listening"
    ;;
  --restore)
    if systemctl is-enabled --quiet "$svc" 2>/dev/null && systemctl is-active --quiet "$svc"; then
      echo "no change: $svc is enabled and running"
    else
      systemctl enable --now "$svc"
      echo "enabled and started: $svc"
    fi
    grdctl --system rdp enable
    echo "enabled RDP (grdctl --system rdp enable)"
    sleep 1
    if listening; then echo "ok   3389/tcp is listening"; else echo "Note: 3389/tcp is not listening yet (check systemctl status $svc)"; fi
    case $(credentials_state) in
      present) echo "credentials are stored (RDP login is possible)" ;;
      absent)
        echo "Note: no credentials are stored (credentials removed with --clear-credentials do not come back). RDP login is not possible until they are set again"
        reconfigure_hint
        ;;
      *)
        echo "Note: cannot tell whether credentials exist; check grdctl --system status"
        reconfigure_hint
        ;;
    esac
    ;;
  *)
    echo "usage: sudo $0 [--clear-credentials | --restore]" >&2
    exit 2
    ;;
esac

# make systemd re-read the unit registrations changed by grdctl's helper program (running units are not restarted)
systemctl daemon-reload
echo "ok   reloaded the systemd configuration (daemon-reload)"
