#!/usr/bin/env bash
# Try the settings GUI (y2-remote-settings) and CLI (y2-remotectl) against a temporary gateway (docs/SETTINGS.md).
#
# Without arguments, it does the following in order.
#   1. Creates a temporary directory (XDG_RUNTIME_DIR, XDG_CONFIG_HOME and XDG_STATE_HOME point inside it)
#   2. Starts a temporary gateway (loopback only; ports 18800 and 18801 by default; a temporary configuration file too)
#   3. Prints commands to try the CLI, and opens the GUI
# Closing the GUI or pressing Ctrl+C stops the temporary gateway and removes the temporary directory.
# The resident gateway's admin socket, configuration file, state and credentials are never touched (the paths are
# compared before anything starts; scripts/lib/test-sandbox.sh).
# The CLI and the GUI follow the environment's language (LANGUAGE, LC_ALL, LC_MESSAGES, LANG); English by default.
#
# Usage: ./scripts/try-settings-gui.sh [--no-gui]
#   --no-gui   go as far as just before opening the GUI, read the status once with the CLI, clean up and exit (for tests without a display)
# Environment: Y2_TRY_PORT (listen port, default 18800; ICE uses the next one), Y2_TRY_TRIAL (confirmation period, default 2m)
#   For tests: Y2_TRY_HOLD=1 (with --no-gui, wait until Ctrl+C), Y2_TRY_SELFTEST_COLLIDE=1 (check that the path check stops it)
set -euo pipefail
cd "$(dirname "$0")/.."
repo=$(pwd)
. scripts/lib/test-sandbox.sh

no_gui=0
case "${1:-}" in
  "") ;;
  --no-gui) no_gui=1 ;;
  -h | --help)
    sed -n '2,16p' "$0" | sed 's/^# \{0,1\}//'
    exit 0
    ;;
  *)
    echo "usage: $0 [--no-gui]" >&2
    exit 2
    ;;
esac
port=${Y2_TRY_PORT:-18800}
ice=$((port + 1))
trial=${Y2_TRY_TRIAL:-2m}
if ! [[ $port =~ ^[0-9]+$ ]] || ((port < 1024 || port > 65534)); then
  echo "Y2_TRY_PORT must be between 1024 and 65534 ($port)" >&2
  exit 2
fi

# ---- The resident gateway's paths (from the current environment; only compared, never opened) ----
y2_sandbox_init
if [[ -n ${XDG_RUNTIME_DIR:-} ]]; then
  real_admin=$XDG_RUNTIME_DIR/y2-remote/admin.sock
else
  real_admin=$HOME/.y2-remote/admin.sock
fi

# ---- Temporary directory ----
tmp=$(mktemp -d "${TMPDIR:-/tmp}/y2-try-settings.XXXXXX")
gw_pid=
# shellcheck disable=SC2329 # called from the trap
cleanup() {
  trap - EXIT INT TERM
  if [[ -n $gw_pid ]] && kill -0 "$gw_pid" 2>/dev/null; then
    kill "$gw_pid" 2>/dev/null || true
    for _ in $(seq 1 50); do kill -0 "$gw_pid" 2>/dev/null || break; sleep 0.1; done
    kill -KILL "$gw_pid" 2>/dev/null || true
  fi
  wait 2>/dev/null || true
  # Remove only the temporary directory this script created
  if [[ $tmp == "${TMPDIR:-/tmp}"/y2-try-settings.* && -d $tmp ]]; then
    rm -rf -- "$tmp"
  fi
  echo "Stopped the temporary gateway and removed the temporary directory."
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

conf=$tmp/config/y2-remote/gateway.conf
admin_sock=$tmp/run/y2-remote/admin.sock
helper_sock=$tmp/run/y2-remote/helper.sock
if [[ ${Y2_TRY_SELFTEST_COLLIDE:-} == 1 ]]; then
  # For tests: make the temporary admin socket the resident one, to check that the check below stops the script
  admin_sock=$real_admin
fi
try_paths=("$admin_sock" "$helper_sock" "$conf" "$tmp/state/y2-remote" "$tmp/config/y2-remote/credentials")

# ---- Check that nothing resident is touched ----
# Exits with "test-sandbox: refusing to use ..." when a path overlaps a resident path
y2_sandbox_guard "${try_paths[@]}"
abs() { realpath -m -- "$1"; }
for t in "${try_paths[@]}"; do
  ta=$(abs "$t")
  case $ta in
    "$(abs "$tmp")"/*) ;;
    *)
      echo "aborting: the temporary path $ta is outside the temporary directory" >&2
      exit 1
      ;;
  esac
done
# Are the ports free (no overlap with the resident gateway or other programs)
for p in "$port" "$ice"; do
  if (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then
    echo "aborting: port $p is in use by another program (change it with Y2_TRY_PORT)" >&2
    exit 1
  fi
done

y2_sandbox_env "$tmp"
envs=("${y2_sandbox_envs[@]}")
mkdir -m 700 "$tmp/bin" "$tmp/config/y2-remote"

# ---- Build ----
echo "Building the gateway and y2-remotectl..."
(cd gateway && CGO_ENABLED=0 go build -o "$tmp/bin/gateway" ./cmd/gateway && CGO_ENABLED=0 go build -o "$tmp/bin/y2-remotectl" ./cmd/y2-remotectl)

# CLI wrappers (always use the temporary environment and admin socket)
cat >"$tmp/bin/ctl" <<WRAP
#!/usr/bin/env bash
exec env ${envs[*]@Q} ${tmp@Q}/bin/y2-remotectl --admin-socket ${admin_sock@Q} "\$@"
WRAP
cat >"$tmp/bin/enroll" <<WRAP
#!/usr/bin/env bash
exec env ${envs[*]@Q} ${tmp@Q}/bin/gateway enroll --admin-socket ${admin_sock@Q} "\$@"
WRAP
chmod 700 "$tmp/bin/ctl" "$tmp/bin/enroll"

printf '# Test configuration file (scripts/try-settings-gui.sh; removed at the end)\nlisten = 127.0.0.1:%d\nice-port = %d\n' "$port" "$ice" >"$conf"
chmod 600 "$conf"

# ---- Temporary gateway ----
env "${envs[@]}" "$tmp/bin/gateway" -config "$conf" -web "$repo/web" -socket "$helper_sock" -admin-socket "$admin_sock" \
  -settings-trial "$trial" >"$tmp/gateway.log" 2>&1 &
gw_pid=$!
for _ in $(seq 1 100); do
  [[ -S $admin_sock ]] && curl -fsS -o /dev/null -m 1 -H "Host: localhost:$port" "http://127.0.0.1:$port/" 2>/dev/null && break
  kill -0 "$gw_pid" 2>/dev/null || break
  sleep 0.1
done
if ! "$tmp/bin/ctl" status >/dev/null 2>&1; then
  echo "The temporary gateway does not start. Log:" >&2
  tail -n 20 "$tmp/gateway.log" >&2
  exit 1
fi

cat <<EOF

Started the temporary gateway (PID $gw_pid, http://localhost:$port/, loopback only).
  Temporary directory: $tmp
  Configuration file:  $conf
  Admin socket:        $admin_sock
  Log:                 $tmp/gateway.log
The resident gateway is not touched. Close the GUI or press Ctrl+C to clean up and exit.

To try the CLI, run these in another terminal (they connect to the temporary gateway):
  $tmp/bin/ctl status
  $tmp/bin/ctl config list
  $tmp/bin/ctl config set idle-timeout=10m
  $tmp/bin/ctl config set ice-port=$((port + 2))     # needs a restart (asks first)
  $tmp/bin/ctl config confirm                        # or config revert
  tail -f $tmp/gateway.log
To try the pending-confirmation banner in a browser, print an enrollment URL with $tmp/bin/enroll --admin and open it.
EOF

if ((no_gui)); then
  echo
  echo "--no-gui: stopping just before the GUI. Reading the status with the CLI:"
  "$tmp/bin/ctl" status
  if [[ ${Y2_TRY_HOLD:-} == 1 ]]; then
    # For tests: wait for Ctrl+C (SIGINT) or SIGTERM, so that the cleanup can be checked
    echo "Y2_TRY_HOLD: waiting for Ctrl+C"
    wait "$gw_pid" || true
  fi
  exit 0
fi

# ---- GUI ----
if ! /usr/bin/python3 -c 'import gi; gi.require_version("Gtk", "4.0"); gi.require_version("Adw", "1")' 2>/dev/null; then
  echo "The GTK4 and libadwaita Python bindings are missing (Ubuntu: python3-gi gir1.2-gtk-4.0 gir1.2-adw-1)." >&2
  exit 1
fi
if [[ -z ${WAYLAND_DISPLAY:-} && -z ${DISPLAY:-} ]]; then
  echo "No display (WAYLAND_DISPLAY, DISPLAY), so the GUI cannot open. Run this from a terminal on the desktop (the CLI commands above work without it)." >&2
  exit 1
fi
echo
echo "Opening the GUI..."
set +e
# The GUI starts with the original environment (with a different XDG_RUNTIME_DIR it cannot find the Wayland socket wayland-0).
# The GUI talks only to the temporary admin socket given with --admin-socket (never the default one; y2remote_settings/protocol.py)
PYTHONDONTWRITEBYTECODE=1 /usr/bin/python3 "$repo/settings-gui/y2-remote-settings" --admin-socket "$admin_sock"
set -e
