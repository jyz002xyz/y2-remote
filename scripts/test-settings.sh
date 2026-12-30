#!/usr/bin/env bash
# Integration test of settings changes (docs/SETTINGS.md). Starts a gateway with temporary XDG_* directories on its own
# port and socket, and checks the following with y2-remotectl (the resident gateway is never touched).
#   1. Changing immediate settings (the PID stays the same; the configuration file is written)
#   2. Refused changes (port below 1024, ICE port equal to the listen port, a port used by another program, no --yes when
#      not run from a terminal)
#   3. Changing the listen port -> restarts with the same PID on the new port, the allowed Origin follows, kept on confirm
#   4. Without a confirmation, the change is reverted at the deadline
#   5. Undo (config revert) restores the previous settings
#   6. When the gateway cannot start with the new settings (port taken), it reverts at once
#   7. recover while the gateway is stopped
#   8. The CLI's languages (English by default, Japanese with LANGUAGE=ja; --json is the same in both)
#   9. The GUI (y2-remote-settings): reading, and with gtk4-broadwayd the window itself, in English and in Japanese
#  10. The audit log (change records carry the changed key and the old and new values)
# Output checks run the CLI with LANG=C.UTF-8 (English), whatever the caller's environment.
#
# Usage: ./scripts/test-settings.sh   (ports 18600-18640 by default; change with Y2_TEST_SETTINGS_PORT)
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init
base=${Y2_TEST_SETTINGS_PORT:-18600}
p1=$base           # first listen port
p2=$((base + 10))  # listen port after the change
p3=$((base + 20))  # port held by another program
p4=$((base + 30))  # port taken to make the start fail
ice=$((base + 1))

tmp=$(mktemp -d /tmp/y2-test-settings.XXXXXX)
bin="$tmp/bin"
y2_sandbox_env "$tmp"
envs=("${y2_sandbox_envs[@]}")
mkdir -p "$bin"
conf="$tmp/config/gateway.conf"
y2_sandbox_guard "$tmp/run/y2-remote/admin.sock" "$tmp/run/y2-remote/helper.sock" "$conf" "$tmp/state/y2-remote" \
  "$tmp/config/y2-remote/credentials"
# English and Japanese environments for the commands whose output is checked
lang_en=(-u LANGUAGE -u LC_ALL -u LC_MESSAGES LANG=C.UTF-8)
lang_ja=(-u LC_ALL -u LC_MESSAGES LANGUAGE=ja LANG=ja_JP.UTF-8)
pids=()
# shellcheck disable=SC2329 # called from the trap
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

fail() {
  echo "NG: $*" >&2
  echo "--- gateway.log (tail)" >&2
  tail -n 40 "$tmp/gateway.log" >&2 || true
  exit 1
}
ok() { echo "OK: $*"; }

CGO_ENABLED=0 go build -o "$bin/gateway" ./gateway/cmd/gateway
CGO_ENABLED=0 go build -o "$bin/y2-remotectl" ./gateway/cmd/y2-remotectl
ctl() { env "${lang_en[@]}" "${envs[@]}" "$bin/y2-remotectl" "$@" </dev/null; }
ctl_ja() { env "${lang_ja[@]}" "${envs[@]}" "$bin/y2-remotectl" "$@" </dev/null; }

answers() { # does HTTP answer on port $1
  curl -fsS -o /dev/null -m 2 -H "Host: localhost:$1" "http://127.0.0.1:$1/" 2>/dev/null
}
wait_answer() {
  for _ in $(seq 1 100); do answers "$1" && return 0; sleep 0.1; done
  return 1
}
status_json() { ctl status --json; }
field() { python3 -c 'import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1], {}, {"d": d}))' "$1"; }

# Take a port (a process that only listens on TCP)
hold_port() {
  python3 -c 'import socket,sys,time
s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen(); time.sleep(600)' "$1" &
  pids+=($!)
  for _ in $(seq 100); do # until it is held (Python can take a while to start on a busy machine)
    (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null && return
    sleep 0.1
  done
  fail "the test program could not hold port $1"
}

# Take port $1 as soon as nobody listens on port $2 any more. The process is there before that: on a busy machine Python
# can take longer to start than the gateway takes to restart
hold_port_after() {
  python3 -c 'import socket,sys,time
port,old,ready=int(sys.argv[1]),int(sys.argv[2]),sys.argv[3]
s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
open(ready, "w").close()
while True:
    try: socket.create_connection(("127.0.0.1", old), 2).close()
    except ConnectionRefusedError: break
    time.sleep(0.02)
s.bind(("127.0.0.1", port)); s.listen(); time.sleep(600)' "$1" "$2" "$tmp/holder.ready" &
  pids+=($!)
  for _ in $(seq 100); do
    [[ -e $tmp/holder.ready ]] && return
    sleep 0.1
  done
  fail "the test program for port $1 does not start"
}

cat >"$conf" <<EOF
# Test configuration file (this comment must survive)
listen = 127.0.0.1:$p1
ice-port = $ice
EOF
chmod 600 "$conf"
cp "$conf" "$tmp/conf.orig"

start_gateway() {
  env "${envs[@]}" "$@" "$bin/gateway" -config "$conf" -web web -settings-trial 8s >>"$tmp/gateway.log" 2>&1 &
  gw=$!
  pids+=("$gw")
  wait_answer "$p1" || fail "the gateway does not start"
}
start_gateway Y2_TEST_RESTART_DELAY=1500ms
pid0=$(status_json | field 'd["pid"]')
[[ $pid0 == "$gw" ]] || fail "the PID in status ($pid0) differs from the started process $gw"
ok "gateway started (PID $gw, port $p1)"

# 1. Immediate settings
ctl config set idle-timeout=10m client-low-latency=false >/dev/null || fail "cannot change immediate settings"
grep -qx 'idle-timeout = 10m0s' "$conf" || fail "not written to the configuration file"
grep -q '^# Test configuration file' "$conf" || fail "the comment was removed"
[[ $(ctl config get idle-timeout) == 10m0s ]] || fail "the value from config get"
[[ $(status_json | field 'd["pid"]') == "$gw" ]] || fail "an immediate change changed the PID"
ctl config unset idle-timeout client-low-latency >/dev/null || fail "cannot unset"
cmp -s "$conf" "$tmp/conf.orig" || fail "unset does not restore the original content"
ok "changing immediate settings and resetting them to the defaults (same PID)"

# 2. Refused changes
set +e
ctl config set listen=127.0.0.1:80 --yes >/dev/null 2>&1; c1=$?
ctl config set ice-port="$p1" --yes >/dev/null 2>&1; c2=$?
hold_port "$p3"
out=$(ctl config set listen=127.0.0.1:"$p3" --yes 2>&1); c3=$?
ctl config set ice-port=$((base + 5)) >/dev/null 2>&1; c4=$?
ctl config set web=/tmp >/dev/null 2>&1; c5=$?
set -e
[[ $c1 == 2 ]] || fail "a port below 1024 was accepted ($c1)"
[[ $c2 == 2 ]] || fail "an ICE port equal to the listen port was accepted ($c2)"
[[ $c3 == 2 && $out == *"in use by another program"* ]] || fail "a port in use was accepted ($c3): $out"
[[ $c4 == 2 ]] || fail "a change that needs a restart went ahead without --yes although not run from a terminal ($c4)"
[[ $c5 == 2 ]] || fail "a setting that cannot be changed was accepted ($c5)"
cmp -s "$conf" "$tmp/conf.orig" || fail "a refused change was written to the configuration file"
ok "refused changes (below 1024, same as ICE, in use, no confirmation, cannot be changed)"

# 3. Changing the listen port, and confirming
out=$(ctl config set listen=127.0.0.1:"$p2" --yes) || fail "cannot change the port: $out"
[[ $out == *"Started with the new settings."* ]] || fail "does not report the start with the new settings: $out"
answers "$p2" || fail "no answer on the new port $p2"
answers "$p1" && fail "the old port $p1 still answers"
st=$(status_json)
[[ $(field 'd["pid"]' <<<"$st") == "$gw" ]] || fail "the restart changed the PID"
[[ $(field 'd["trial"]["phase"]' <<<"$st") == trial ]] || fail "not pending confirmation"
field '" ".join(d["urls"])' <<<"$st" | grep -q "http://localhost:$p2" || fail "the allowed Origin did not follow the new port"
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "Host: localhost:$p2" -H "Origin: http://localhost:$p2" \
  -H 'Content-Type: application/json' -d '{}' "http://127.0.0.1:$p2/api/settings/confirm")
[[ $code == 401 ]] || fail "the confirm API without a login returned $code (expected 401)"
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "Host: localhost:$p2" -H "Origin: http://localhost:$p1" \
  -H 'Content-Type: application/json' -d '{}' "http://127.0.0.1:$p2/api/settings/confirm")
[[ $code == 403 ]] || fail "the old port's Origin was accepted ($code)"
ctl config confirm >/dev/null || fail "cannot confirm"
[[ $(status_json | field 'd.get("trial")') == None ]] || fail "still pending after the confirmation"
grep -qx "listen = 127.0.0.1:$p2" "$conf" || fail "the confirmed setting is not in the configuration file"
ok "port change (same PID, now on $p2; the Origin follows; kept on confirm)"

# Change it back (confirmed)
ctl config set listen=127.0.0.1:"$p1" --yes >/dev/null || fail "cannot change the port back"
ctl config confirm >/dev/null
answers "$p1" || fail "no answer on the original port"

# 4. Reverted at the deadline
cp "$conf" "$tmp/conf.before"
ctl config set ice-port=$((base + 2)) --yes >/dev/null || fail "cannot change the ICE port"
[[ $(status_json | field 'd["trial"]["phase"]') == trial ]] || fail "not pending confirmation"
for _ in $(seq 1 120); do
  r=$(status_json 2>/dev/null | field '(d.get("last") or {}).get("reason")' 2>/dev/null || true)
  [[ $r == timeout ]] && break
  sleep 0.25
done
[[ $r == timeout ]] || fail "not reverted at the deadline ($r)"
wait_answer "$p1" || fail "no answer after reverting"
cmp -s "$conf" "$tmp/conf.before" || fail "the configuration file was not restored at the deadline"
[[ $(status_json | field 'd["pid"]') == "$gw" ]] || fail "the PID changed"
ok "without a confirmation, reverted at the deadline (8 s)"

# 5. Undo
ctl config set ice-port=$((base + 3)) --yes >/dev/null || fail "cannot change the ICE port"
ctl config revert --yes >/dev/null || fail "cannot undo"
sleep 0.5
wait_answer "$p1" || fail "no answer after undoing"
for _ in $(seq 1 40); do
  [[ $(status_json 2>/dev/null | field '(d.get("last") or {}).get("reason")' 2>/dev/null || true) == request ]] && break
  sleep 0.25
done
[[ $(status_json | field 'd["last"]["reason"]') == request ]] || fail "no record of the undo"
cmp -s "$conf" "$tmp/conf.before" || fail "undo did not restore the configuration file"
ok "undo (config revert) restores the previous settings"

# 6. Cannot start with the new settings (the port is taken during the restart)
hold_port_after "$p4" "$p1"
ctl config set listen=127.0.0.1:"$p4" --yes >"$tmp/ctl6.out" 2>&1 &
ctlpid=$!
set +e
wait "$ctlpid"; c6=$?
set -e
if [[ $c6 != 1 ]] || ! grep -q 'the previous settings were restored' "$tmp/ctl6.out"; then
  fail "does not report the revert although the start failed ($c6): $(cat "$tmp/ctl6.out")"
fi
wait_answer "$p1" || fail "no answer on the original port"
[[ $(status_json | field 'd["last"]["reason"]') == start_failed ]] || fail "no record of the failed start"
cmp -s "$conf" "$tmp/conf.before" || fail "the configuration file was not restored although the start failed"
[[ $(status_json | field 'd["pid"]') == "$gw" ]] || fail "the PID changed"
ok "when the gateway cannot start with the new settings, it reverts at once"

# 7. recover while stopped
ctl config set ice-port=$((base + 4)) --yes >/dev/null || fail "cannot change the ICE port"
cp "$conf" "$tmp/conf.pending"
# Refused while the gateway runs, also when the admin socket cannot be found
ctl recover --config "$conf" >"$tmp/recover.out" 2>&1 && fail "recover worked while the gateway was running"
ctl recover --config "$conf" --admin-socket "$tmp/none.sock" >"$tmp/recover.out" 2>&1 &&
  fail "recover worked while the gateway was running (another admin socket)"
grep -q "The gateway is running" "$tmp/recover.out" || fail "recover does not say that the gateway is running: $(cat "$tmp/recover.out")"
kill "$gw"
for _ in $(seq 1 50); do kill -0 "$gw" 2>/dev/null || break; sleep 0.1; done
grep -q "ice-port = $((base + 4))" "$conf" || fail "the change was not written"
# Without --config only the user settings file may be restored, and this gateway uses another one
ctl recover >"$tmp/recover.out" 2>&1 && fail "recover restored a file it was not told about"
cmp -s "$conf" "$tmp/conf.pending" || fail "a refused recover changed the configuration file"
out=$(ctl recover --config "$conf") || fail "recover failed: $out"
cmp -s "$conf" "$tmp/conf.before" || fail "recover did not restore the configuration file"
[[ ! -e $tmp/state/y2-remote/settings-pending.json ]] || fail "the pending state was left behind"
start_gateway
[[ $(status_json | field 'd.get("trial")') == None ]] || fail "still pending after recover"
ok "recover while the gateway is stopped"

# 8. The CLI's languages: English by default, Japanese with LANGUAGE=ja; --json does not depend on the language
out=$(ctl status) || fail "status failed: $out"
[[ $out == *"Gateway: running"* ]] || fail "status in English: $out"
out=$(ctl_ja status) || fail "status (ja) failed: $out"
# The expected text is the Japanese translation of "Gateway: running" (gateway/cmd/y2-remotectl/messages_ja.go)
[[ $out == *"ゲートウェイ: 動作中"* ]] || fail "status in Japanese: $out"
out=$(ctl config list) || fail "config list failed"
[[ $out == *"# Server settings"* ]] || fail "config list in English: $out"
out=$(ctl_ja config list) || fail "config list (ja) failed"
[[ $out == *"# サーバーの設定"* ]] || fail "config list in Japanese: $out"
for args in "config list --json" "config get listen --json" "status --json"; do
  # shellcheck disable=SC2086 # split the arguments on purpose
  en=$(ctl $args) || fail "$args failed"
  # shellcheck disable=SC2086
  ja=$(ctl_ja $args) || fail "$args (ja) failed"
  [[ $en == "$ja" ]] || fail "$args differs between English and Japanese: $en / $ja"
done
ok "CLI languages (English by default, Japanese with LANGUAGE=ja; --json is identical in both)"

# 9. The GUI (y2-remote-settings): read and write through the parts that do not need GTK, and drive the window when
#    gtk4-broadwayd is available
gui=settings-gui
for lang in en ja; do
  if [[ $lang == ja ]]; then lenv=("${lang_ja[@]}"); else lenv=("${lang_en[@]}"); fi
  out=$(env "${lenv[@]}" PYTHONDONTWRITEBYTECODE=1 "${envs[@]}" python3 "$gui/y2-remote-settings" --list) || fail "y2-remote-settings --list failed ($lang)"
  grep -q "^listen = 127.0.0.1:$p1" <<<"$out" || fail "y2-remote-settings --list output ($lang): $out"
done
ok "y2-remote-settings --list (reading without GTK; English and Japanese)"
if command -v gtk4-broadwayd >/dev/null && /usr/bin/python3 -c 'import gi; gi.require_version("Adw", "1")' 2>/dev/null; then
  bd=":$((base % 100 + 40))"
  env "${envs[@]}" gtk4-broadwayd "$bd" >"$tmp/broadway.log" 2>&1 &
  pids+=($!)
  sleep 0.5
  for lang in en ja; do
    if [[ $lang == ja ]]; then
      lenv=(LANGUAGE=ja LANG=ja_JP.UTF-8)
      np=$((base + 8))
    else
      lenv=(LANGUAGE=en LANG=C.UTF-8)
      np=$((base + 7))
    fi
    env -u DBUS_SESSION_BUS_ADDRESS -u LC_ALL -u LC_MESSAGES PYTHONDONTWRITEBYTECODE=1 "${envs[@]}" "${lenv[@]}" \
      GDK_BACKEND=broadway BROADWAY_DISPLAY="$bd" /usr/bin/python3 "$gui/tests/gui_smoke.py" \
      "$tmp/run/y2-remote/admin.sock" "$np" "$lang" >"$tmp/gui-$lang.log" 2>&1 ||
      { grep -v "^time=" "$tmp/gui-$lang.log" >&2; fail "the GUI test failed ($lang)"; }
    grep -q "^GUI-SELFTEST language $lang" "$tmp/gui-$lang.log" || fail "the GUI test did not run in $lang"
    echo "  GUI checks ($lang): $(grep -c '^GUI-SELFTEST ok' "$tmp/gui-$lang.log")"
    grep -q "ice-port = $np" "$conf" || fail "the setting confirmed in the GUI is not in the configuration file ($lang)"
    ctl config set ice-port=$ice client-hud-details=false --yes >/dev/null && ctl config confirm >/dev/null
    env -u DBUS_SESSION_BUS_ADDRESS -u LC_ALL -u LC_MESSAGES PYTHONDONTWRITEBYTECODE=1 "${envs[@]}" "${lenv[@]}" \
      GDK_BACKEND=broadway BROADWAY_DISPLAY="$bd" /usr/bin/python3 "$gui/tests/guide_smoke.py" "$lang" >"$tmp/guide-$lang.log" 2>&1 ||
      { cat "$tmp/guide-$lang.log" >&2; fail "the setup guide test failed ($lang)"; }
    echo "  setup guide checks ($lang): $(grep -c '^GUI-SELFTEST ok' "$tmp/guide-$lang.log")"
  done
  ok "GUI window (broadway; English and Japanese: immediate change, restart confirmation, confirming from the pending dialog, no gateway)"
else
  echo "SKIP script/test-settings (the GUI window): gtk4-broadwayd or the GTK4/libadwaita Python bindings are missing"
fi

# 10. Audit log
audit="$tmp/state/y2-remote/audit.log"
for ev in settings_change settings_trial settings_confirm; do
  grep -q "\"event\":\"$ev\"" "$audit" || fail "$ev is not in the audit log"
done
for r in timeout request start_failed; do
  grep -q "\"event\":\"settings_revert\".*\"reason\":\"$r\"" "$audit" || fail "the revert ($r) is not in the audit log"
done
grep -q "\"key\":\"listen\",\"old\":\"127.0.0.1:$p1\",\"new\":\"127.0.0.1:$p2\"" "$audit" || fail "the old and new values are not in the audit log"
grep -q '"by":"y2-remotectl"' "$audit" || fail "by is not in the audit log"
ok "audit log"
echo "settings integration test: all OK"
