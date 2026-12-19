#!/usr/bin/env bash
# Makes logind ignore the lid switch (ignore on battery, on AC power and when docked). Optional
# (contrib/system/README.md).
# **Run as root** (sudo ./contrib/system/lid-ignore.sh [--restore]). Safe to run any number of times (idempotent).
# Viewing the state does not need root: ./contrib/system/lid-ignore.sh --status
#
# Purpose: on a laptop with the lid closed (or a machine whose lid sensor wrongly reports "closed"), keep the headless
# session from being locked or suspended and becoming unusable remotely.
#
#   What it changes: puts /etc/systemd/logind.conf.d/70-y2-remote-lid-ignore.conf (HandleLidSwitch,
#     HandleLidSwitchExternalPower and HandleLidSwitchDocked set to ignore). Existing settings (logind.conf, and
#     files in logind.conf.d read earlier by name order) are not rewritten; this file, read later, overrides them
#   Applying: systemctl reload systemd-logind (Type=notify-reload, so it only re-reads the settings on SIGHUP.
#     logind is not restarted, so sessions (including the headless session) are not cut). restart is not used
#   --restore: removes this file and reloads (back to the previous settings)
#
# Not touched: other logind configuration files, udev rules, GNOME settings.
# Caution: the machine really does not sleep when the lid is closed (watch heat and battery). libinput disabling the
# touchpad based on the lid state is not fixed by this.
set -euo pipefail

dir=/etc/systemd/logind.conf.d
file=$dir/70-y2-remote-lid-ignore.conf
keys=(HandleLidSwitch HandleLidSwitchExternalPower HandleLidSwitchDocked)

content() {
  cat <<'EOF'
# y2-remote: ignore the lid switch (on battery, on AC power and when docked).
# Prevents the headless session from being locked or suspended. Overrides settings read earlier by name order.
# Created by: contrib/system/lid-ignore.sh  To undo: sudo ./contrib/system/lid-ignore.sh --restore
[Login]
HandleLidSwitch=ignore
HandleLidSwitchExternalPower=ignore
HandleLidSwitchDocked=ignore
EOF
}

prop() {
  busctl get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager "$1" |
    sed 's/^s //; s/"//g'
}
logind_pid() { systemctl show -p MainPID --value systemd-logind.service; }
nsessions() { loginctl list-sessions --no-legend | wc -l; }

status() {
  echo "Values logind is actually using:"
  local k
  for k in "${keys[@]}"; do printf '  %-30s %s\n' "$k" "$(prop "$k")"; done
  echo "  LidClosed=$(busctl get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager LidClosed | sed 's/^b //'), OnExternalPower=$(busctl get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager OnExternalPower | sed 's/^b //'), logind PID $(logind_pid)"
  echo "Drop-ins ($dir):"
  if [[ -d $dir ]] && compgen -G "$dir/*.conf" >/dev/null; then
    local f
    for f in "$dir"/*.conf; do echo "  $(basename "$f")"; done
  else
    echo "  (none)"
  fi
  if systemd-inhibit --list --no-pager --no-legend 2>/dev/null | grep -q handle-lid-switch; then
    echo "  Note: there is a handle-lid-switch inhibitor (it takes precedence over the logind settings)"
  fi
}

# returns whether the values are as expected (want is ignore, or empty after --restore = not checked)
check_all() {
  local want=$1 k v ok=0
  for k in "${keys[@]}"; do
    v=$(prop "$k")
    if [[ $v == "$want" ]]; then echo "  ok   $k=$v"; else echo "  FAIL $k=$v (expected $want)" >&2; ok=1; fi
  done
  return $ok
}

reload_logind() {
  local pid0 n0 pid1 n1
  pid0=$(logind_pid); n0=$(nsessions)
  systemctl reload systemd-logind.service
  sleep 1
  pid1=$(logind_pid); n1=$(nsessions)
  echo "systemctl reload systemd-logind: PID $pid0 -> $pid1, sessions $n0 -> $n1"
  if [[ $pid0 != "$pid1" ]]; then echo "FAIL logind PID changed (it was restarted)" >&2; return 1; fi
  if [[ $n0 != "$n1" ]]; then echo "FAIL the number of sessions changed" >&2; return 1; fi
}

case ${1:-} in
  --status)
    status
    exit 0
    ;;
  --print) # only prints the content to be installed (for tests; no root needed)
    content
    exit 0
    ;;
  "" | --restore) ;;
  *)
    echo "usage: sudo $0 [--restore]   view the state only: $0 --status" >&2
    exit 2
    ;;
esac

if ((EUID != 0)); then
  echo "run as root (sudo $0 ${*:-}). To view the state only: $0 --status" >&2
  exit 1
fi

case ${1:-} in
  "")
    tmp=$(mktemp)
    trap 'rm -f "$tmp"' EXIT
    content >"$tmp"
    if [[ -f $file ]] && cmp -s "$tmp" "$file"; then
      echo "no change: $file has the same content"
    else
      install -d -m 0755 "$dir"
      install -m 0644 -o root -g root "$tmp" "$file"
      echo "installed: $file"
    fi
    # even if the file is the same, apply it if logind has not re-read it (decided by the values)
    if check_all ignore >/dev/null 2>&1; then
      echo "no change: logind is already running with ignore"
    else
      reload_logind
    fi
    check_all ignore
    echo "ok   the lid switch is ignored (on battery, on AC power and when docked)"
    ;;
  --restore)
    if [[ -f $file ]]; then
      rm -f "$file"
      echo "removed: $file"
      reload_logind
    elif check_all ignore >/dev/null 2>&1; then
      # the file is gone, but logind has not re-read its settings (still the old values)
      echo "$file does not exist, but logind is still using ignore; making it re-read"
      reload_logind
    else
      echo "no change: $file does not exist"
    fi
    status
    echo "(back to the previous values from logind.conf and the other settings)"
    ;;
esac
