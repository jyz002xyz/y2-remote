#!/usr/bin/env bash
# When running from source, installs and enables the user units for the resident services (deploy/systemd-user/).
# **Run it as your own user** (no sudo needed). It can be run any number of times (idempotent). Not used with a
# package installation (the units are in /usr/lib/systemd/user/).
#
#   ./scripts/install-user-units.sh              install and enable
#   ./scripts/install-user-units.sh --uninstall  stop and disable, and remove the installed files (undo)
#
# What is installed and enabled (in ~/.config/systemd/user/; @...@ is replaced with absolute paths such as this
# repository's bin/)
#   - y2-remote-gateway.service: always running (default.target; from boot if lingering is enabled). Configured with the
#     configuration file
#   - y2-remote-helper.service: started and stopped with graphical-session.target. Its ExecCondition makes it run only
#     in a seatless (headless) session; it does not start in the local seat0 session
#   - y2-remote-shell.service: installed, but not enabled (terminals are off by default; docs/TERMINAL.md)
# bin/gateway and bin/helper-linux are built here too.
set -euo pipefail
cd "$(dirname "$0")/.."
repo=$(pwd)
dir=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
units=(y2-remote-gateway.service y2-remote-helper.service y2-remote-shell.service)

if ((EUID == 0)); then
  echo "run this as your own user (no sudo needed)" >&2
  exit 1
fi

if [[ ${1:-} == --uninstall ]]; then
  for u in "${units[@]}"; do
    if [[ -f $dir/$u ]]; then
      systemctl --user disable --now "$u" 2>/dev/null || true
      rm -f "$dir/$u"
      echo "stopped, disabled and removed: $u"
    else
      echo "unchanged: $u does not exist"
    fi
  done
  systemctl --user daemon-reload
  systemctl --user reset-failed "${units[@]}" 2>/dev/null || true
  exit 0
elif [[ -n ${1:-} ]]; then
  echo "usage: $0 [--uninstall]" >&2
  exit 2
fi

if [[ $(loginctl show-user "$(id -un)" -p Linger --value 2>/dev/null) != yes ]]; then
  echo "note: lingering is not enabled, so the gateway runs only while this user is logged in" >&2
fi
mkdir -p bin "$dir"
CGO_ENABLED=0 go build -o bin/gateway ./gateway/cmd/gateway
CGO_ENABLED=0 go build -o bin/helper-linux ./helper-linux/cmd/helper-linux
# y2-capture (the path that draws the cursor locally; capture/). If it cannot be built, it is not installed (the helper
# draws the cursor into the video)
if pkg-config --exists libpipewire-0.3 gstreamer-app-1.0 gstreamer-allocators-1.0 gstreamer-video-1.0 2>/dev/null; then
  command make -s -C capture out/y2-capture
  install -m 0755 capture/out/y2-capture bin/y2-capture.new && mv -f bin/y2-capture.new bin/y2-capture
  echo "built: bin/y2-capture"
else
  rm -f bin/y2-capture
  echo "note: the packages needed to build y2-capture are missing (README, \"Building from source\"); the cursor is drawn into the video" >&2
fi

# Folder for files received from the client with clipboard sharing (D14; docs/CLIPBOARD.md section 6). It must exist
# before the helper starts so that the sandbox drop-in can make it writable. A symbolic link or a folder of another
# user is left alone (the helper then refuses to receive files)
downloads=$HOME/Downloads/y2-remote
if [[ -L $downloads || (-e $downloads && ! -d $downloads) ]]; then
  echo "warning: $downloads is not a plain folder; files from the client will not be received" >&2
elif [[ ! -d $downloads ]]; then
  (umask 077 && mkdir -p "$downloads")
  chmod 0700 "$downloads"
  echo "created: $downloads"
elif [[ -O $downloads ]]; then
  chmod 0700 "$downloads"
else
  echo "warning: $downloads is not owned by $(id -un); files from the client will not be received" >&2
fi

changed=0
for u in "${units[@]}"; do
  sed -e "s|@WORKDIR@|$repo|g" -e "s|@GATEWAY@|$repo/bin/gateway -web $repo/web|g" -e "s|@GATEWAYBIN@|$repo/bin/gateway|g" \
    -e "s|@HELPER@|$repo/bin/helper-linux|g" -e "s|@IS_HEADLESS@|$repo/scripts/is-headless-session.sh|g" \
    "deploy/systemd-user/$u" >"$dir/.$u.tmp"
  if [[ -f $dir/$u ]] && cmp -s "$dir/.$u.tmp" "$dir/$u"; then
    rm -f "$dir/.$u.tmp"
    echo "unchanged: $dir/$u"
  else
    mv "$dir/.$u.tmp" "$dir/$u"
    echo "installed: $dir/$u"
    changed=1
  fi
done
((changed)) && systemctl --user daemon-reload

systemctl --user enable y2-remote-gateway.service y2-remote-helper.service
# A running gateway whose executable was replaced by the build above still runs the old code (its /proc/PID/exe
# reads "... (deleted)"): restart it too
pid=$(systemctl --user show -p MainPID --value y2-remote-gateway.service 2>/dev/null || echo 0)
if [[ ${pid:-0} != 0 ]] && [[ $(readlink "/proc/$pid/exe" 2>/dev/null) != "$repo/bin/gateway" ]]; then
  echo "the running gateway (PID $pid) uses an older build: restarting it"
  changed=1
fi
# Start the gateway now (restart it if something changed). helper-linux is left to the graphical session
if ((changed)); then
  systemctl --user restart y2-remote-gateway.service
else
  systemctl --user start y2-remote-gateway.service
fi
if systemctl --user is-active --quiet graphical-session.target; then
  # Already inside a headless session: start it now (in seat0, ExecCondition keeps it from starting)
  systemctl --user start y2-remote-helper.service || true
fi
# The helper belongs to the graphical session and is not restarted here; say so when it still runs an older build
hpid=$(systemctl --user show -p MainPID --value y2-remote-helper.service 2>/dev/null || echo 0)
if [[ ${hpid:-0} != 0 ]] && [[ $(readlink "/proc/$hpid/exe" 2>/dev/null) != "$repo/bin/helper-linux" ]]; then
  echo "note: the running helper (PID $hpid) uses an older build; to use the new one:"
  echo "  systemctl --user restart y2-remote-helper.service"
fi
echo
systemctl --user --no-pager --lines=3 status "${units[@]}" || true
