#!/usr/bin/env bash
# Starts an isolated ibus-daemon (its own D-Bus session, temporary XDG directories, in-memory GSettings) and checks
# helper-linux's IBus engine (y2-remote-commit): registration, switching, committed text, restoring, and the state
# after disconnecting. The real desktop's IBus (the user's ibus-daemon) is not touched. No sudo needed.
# The temporary directories are checked against the resident y2-remote paths (scripts/lib/test-sandbox.sh).
#
# Usage: ./scripts/ibus-sandbox-test.sh [time between restoring and disconnecting (default 0s)]
# shellcheck disable=SC2016 # the string passed to the inner bash -c
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init
hold=${1:-0s}
tmp=$(mktemp -d /tmp/y2-ibus-sandbox.XXXXXX)
trap 'rm -rf "$tmp"' EXIT
y2_sandbox_env "$tmp"
mkdir -m 700 "$tmp/cache" "$tmp/bin"
y2_sandbox_guard "$tmp/state" "$tmp/state/y2-remote"
# The executable goes to the temporary directory (the repository's bin/ may be used by the resident units)
CGO_ENABLED=0 go build -o "$tmp/bin/spike" ./helper-linux/cmd/spike
env -u WAYLAND_DISPLAY -u DISPLAY -u IBUS_ADDRESS -u DBUS_SESSION_BUS_ADDRESS \
  XDG_CONFIG_HOME="$tmp/config" XDG_CACHE_HOME="$tmp/cache" XDG_RUNTIME_DIR="$tmp/run" XDG_STATE_HOME="$tmp/state" \
  GSETTINGS_BACKEND=memory GIO_USE_VFS=local \
  dbus-run-session -- bash -c '
    set -u
    ibus-daemon --panel disable --cache none --address "unix:path='"$tmp"'/ibus.sock" >"'"$tmp"'/daemon.log" 2>&1 &
    d=$!
    for _ in $(seq 1 50); do [[ -S '"$tmp"'/ibus.sock ]] && break; sleep 0.1; done
    sleep 0.5
    "'"$tmp"'/bin/spike" ibustest -address "unix:path='"$tmp"'/ibus.sock" -dir "'"$tmp"'/state" -hold '"$hold"' -engine '"${Y2_IBUS_SANDBOX_ENGINE:-xkb:jp::jpn}"'
    st=$?
    if [[ -n ${Y2_IBUS_SANDBOX_LIST:-} ]]; then
      gdbus call --address "unix:path='"$tmp"'/ibus.sock" --dest org.freedesktop.IBus --object-path /org/freedesktop/IBus \
        --method org.freedesktop.DBus.Properties.Get org.freedesktop.IBus Engines 2>&1 | grep -o "IBusEngineDesc'"'"', @a{sv} {}, '"'"'[^'"'"']*" | head -20
      echo "--- daemon.log"; tail -20 "'"$tmp"'/daemon.log"
    fi
    kill $d; wait $d 2>/dev/null
    exit $st'
