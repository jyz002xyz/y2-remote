#!/usr/bin/env bash
# 隔離した ibus-daemon（専用の D-Bus のセッション、一時的な XDG のディレクトリ、メモリ上の GSettings）を起動し、
# helper-linux の IBus のエンジン（y2-remote-commit）の登録・切り替え・確定文字列・復元・切断の後の状態を確かめる。
# 実際のデスクトップの IBus（ユーザーの ibus-daemon）には触れない。sudo は要らない。
#
# 使い方: ./scripts/ibus-sandbox-test.sh [復元してから切断するまでの時間（既定 0s）]
# shellcheck disable=SC2016 # 内側の bash -c に渡す文字列
set -euo pipefail
cd "$(dirname "$0")/.."
hold=${1:-0s}
CGO_ENABLED=0 go build -o bin/spike ./helper-linux/cmd/spike
tmp=$(mktemp -d /tmp/y2-ibus-sandbox.XXXXXX)
trap 'rm -rf "$tmp"' EXIT
mkdir -m 700 "$tmp/config" "$tmp/cache" "$tmp/run" "$tmp/state"
env -u WAYLAND_DISPLAY -u DISPLAY -u IBUS_ADDRESS -u DBUS_SESSION_BUS_ADDRESS \
  XDG_CONFIG_HOME="$tmp/config" XDG_CACHE_HOME="$tmp/cache" XDG_RUNTIME_DIR="$tmp/run" GSETTINGS_BACKEND=memory GIO_USE_VFS=local \
  dbus-run-session -- bash -c '
    set -u
    ibus-daemon --panel disable --cache none --address "unix:path='"$tmp"'/ibus.sock" >"'"$tmp"'/daemon.log" 2>&1 &
    d=$!
    for _ in $(seq 1 50); do [[ -S '"$tmp"'/ibus.sock ]] && break; sleep 0.1; done
    sleep 0.5
    ./bin/spike ibustest -address "unix:path='"$tmp"'/ibus.sock" -dir "'"$tmp"'/state" -hold '"$hold"' -engine '"${Y2_IBUS_SANDBOX_ENGINE:-xkb:jp::jpn}"'
    st=$?
    if [[ -n ${Y2_IBUS_SANDBOX_LIST:-} ]]; then
      gdbus call --address "unix:path='"$tmp"'/ibus.sock" --dest org.freedesktop.IBus --object-path /org/freedesktop/IBus \
        --method org.freedesktop.DBus.Properties.Get org.freedesktop.IBus Engines 2>&1 | grep -o "IBusEngineDesc'"'"', @a{sv} {}, '"'"'[^'"'"']*" | head -20
      echo "--- daemon.log"; tail -20 "'"$tmp"'/daemon.log"
    fi
    kill $d; wait $d 2>/dev/null
    exit $st'
