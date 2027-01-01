#!/usr/bin/env bash
# With the virtual authenticator of headless Chrome (DevTools Protocol WebAuthn.addVirtualAuthenticator), checks
# "enroll -> register -> log in -> receive video -> input round trip -> release_all", iPhone-like touch gestures
# (tap, drag) and text input round trips automatically (run on localhost), and switching the display language with the
# HUD select. Then checks login, video, input round trips and certificate reloading with the direct TLS setup
# (self-signed certificate, an RP ID domain shared by all hosts, the Origin with the listen port).
#
# So as not to touch real credentials, audit logs or sockets, the gateway and the mock helper run with temporary
# directories as XDG_* on separate ports (18443/18444 by default, 18453/18454 for direct TLS) and are cleaned up at
# the end. The temporary paths are checked with scripts/lib/test-sandbox.sh before anything starts.
#
# Then checks the idle disconnect (a gateway with short times) (2026-12-19), in English and in Japanese (browser
# language ja: the warning and the disconnect reason must be shown in Japanese).
#
# Usage: ./scripts/selftest-chrome.sh [time limit in seconds (default 420; raised from 40 when the Japanese input check
# was added, from 120 when the clipboard check was added, from 160 when the HUD tab fit check was added, from 200
# when the own keyboard's phrase and swipe checks were added, and from 280 when the gesture settings checks were added;
# the first run takes about 290 seconds of it)]
# Y2_HUD_SHOTS=DIR keeps screenshots of the HUD tabs at each screen size of the fit check in DIR.
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init
secs=${1:-420}
port=${Y2_SELFTEST_PORT:-18443}
ice_port=$((port + 1))

chrome=$(command -v google-chrome || command -v chromium || command -v chromium-browser || true)
if [[ -z $chrome ]]; then
  echo "Chrome/Chromium not found" >&2
  exit 1
fi

tmp=$(mktemp -d /tmp/y2-selftest.XXXXXX)
# Build the executables in the temporary directory (the repository's bin/ is used by the resident units, so it is not
# overwritten. 2026-12-15)
bin="$tmp/bin"
mkdir -p "$bin"
mkdir -m 700 "$tmp/run"
envs=(XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config" XDG_STATE_HOME="$tmp/state")
pids=()
# shellcheck disable=SC2329 # called from the trap
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  # Stop any Chrome left behind (e.g. when selftest-cdp was killed; only those using this script's profiles) before removing
  pkill -KILL -f -- "--user-data-dir=$tmp/chrome/" 2>/dev/null || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT # Ctrl+C and TERM also go through the EXIT trap (cleanup)
trap 'exit 143' TERM
# The temporary profiles of headless Chrome are kept in this temporary directory (selftest-cdp removes them after each
# run; anything left is removed above)
export Y2_SELFTEST_PROFILE_ROOT="$tmp/chrome"
# Refuse to start if any path used below overlaps the resident y2-remote's sockets, configuration or state
y2_sandbox_guard "$tmp" "$tmp/run" "$tmp/config" "$tmp/state" "$tmp/run/y2-remote" "$tmp/config/y2-remote" "$tmp/state/y2-remote" \
  "$tmp/state/y2-remote/audit.log" "$tmp/config/y2-remote/credentials" "$Y2_SELFTEST_PROFILE_ROOT" \
  "$tmp/tls" "$tmp/tls/run" "$tmp/tls/config" "$tmp/tls/state" "$tmp/tls/certs" \
  "$tmp/idle" "$tmp/idle/run" "$tmp/idle/config" "$tmp/idle/state"
CGO_ENABLED=0 go build -o "$bin/gateway" ./gateway/cmd/gateway
CGO_ENABLED=0 go build -o "$bin/mockhelper" ./mockhelper
CGO_ENABLED=0 go build -o "$bin/selftest-cdp" ./gateway/cmd/selftest-cdp
CGO_ENABLED=0 go build -o "$bin/y2-remotectl" ./gateway/cmd/y2-remotectl

# The big keys of the own keyboard, with a gateway of their own, beside the checks below (its result: at the end)
Y2_SELFTEST_BIN="$bin" ./scripts/selftest-bigkeys.sh >"$tmp/big.log" 2>&1 &
big_pid=$!
pids+=("$big_pid")
# Input when the connection is interrupted, in the same way
Y2_SELFTEST_BIN="$bin" ./scripts/selftest-interrupt.sh >"$tmp/interrupt.log" 2>&1 &
int_pid=$!
pids+=("$int_pid")
Y2_SELFTEST_BIN="$bin" ./scripts/selftest-interrupt.sh 180 windows >"$tmp/interrupt-windows.log" 2>&1 &
intwin_pid=$!
pids+=("$intwin_pid")
# A gateway that trusts its helper less
Y2_SELFTEST_BIN="$bin" ./scripts/selftest-interrupt.sh 180 low-trust >"$tmp/low-trust.log" 2>&1 &
low_pid=$!
pids+=("$low_pid")
# The sound of the host
Y2_SELFTEST_BIN="$bin" ./scripts/selftest-interrupt.sh 180 sound >"$tmp/sound.log" 2>&1 &
sound_pid=$!
pids+=("$sound_pid")
# The own keyboard that comes and goes by itself
Y2_SELFTEST_BIN="$bin" ./scripts/selftest-interrupt.sh 180 autokbd >"$tmp/autokbd.log" 2>&1 &
autokbd_pid=$!
pids+=("$autokbd_pid")
# The practice page
Y2_SELFTEST_BIN="$bin" ./scripts/selftest-interrupt.sh 180 practice >"$tmp/practice.log" 2>&1 &
practice_pid=$!
pids+=("$practice_pid")
# A terminal in the page (needs tmux)
Y2_SELFTEST_BIN="$bin" ./scripts/selftest-interrupt.sh 180 terminal >"$tmp/terminal.log" 2>&1 &
term_pid=$!
pids+=("$term_pid")
# Every control of the panel on many screens, in two halves: together they would take most of the time limit
Y2_SELFTEST_BIN="$bin" Y2_REACH_ONLY='^iphone-' ./scripts/selftest-interrupt.sh 300 reach >"$tmp/reach.log" 2>&1 &
reach_pid=$!
Y2_SELFTEST_BIN="$bin" Y2_REACH_ONLY='^(folding|ipad)-' Y2_SELFTEST_REACH_PORT=18583 ./scripts/selftest-interrupt.sh 300 reach >"$tmp/reach2.log" 2>&1 &
reach2_pid=$!
pids+=("$reach_pid" "$reach2_pid")

# -ime-reverted: report "the host input source was switched back" every time committed text arrives with the IBus
# method (to check that the notice appears only once per connection). -input-blocked-key F24: each F24 press toggles
# input_blocked (selftest-cdp checks that the notice is shown and hidden; 2026-12-20). -capture-closed-key F23: F23
# reports that screen sharing was stopped on the host (selftest-cdp checks that it stays stopped until "Reconnect").
# -hold-cursor-key F22: F22 keeps the host cursor where it is (selftest-cdp checks positions next to it)
env "${envs[@]}" "$bin"/mockhelper -ime-reverted -input-blocked-key F24 -capture-closed-key F23 -hold-cursor-key F22 >"$tmp/mock.log" 2>&1 &
pids+=($!)
# -debug: log the text input path (the src of input messages) to check it. -dev-selftest: let the client run its
# selftests (#selftest)
env "${envs[@]}" "$bin"/gateway -dev-selftest -config none -web web -host-layout jp -listen "127.0.0.1:$port" -ice-port "$ice_port" -debug >"$tmp/gateway.log" 2>&1 &
pids+=($!)

for _ in $(seq 1 50); do
  curl -fsS -o /dev/null -H "Host: localhost:$port" "http://127.0.0.1:$port/" 2>/dev/null && break
  sleep 0.2
done

# Unauthenticated, only the login page is served
if ! curl -fsS -H "Host: localhost:$port" "http://127.0.0.1:$port/" | grep -q 'login.js'; then
  echo "unauthenticated / is not the login page" >&2
  cat "$tmp/gateway.log" >&2
  exit 1
fi
code=$(curl -s -o /dev/null -w '%{http_code}' -H "Host: localhost:$port" "http://127.0.0.1:$port/app.js")
[[ $code == 401 ]] || { echo "unauthenticated app.js returned $code" >&2; exit 1; }
# The translation files are public (the login page uses them too)
for f in i18n.js i18n/ja.js; do
  code=$(curl -s -o /dev/null -w '%{http_code}' -H "Host: localhost:$port" "http://127.0.0.1:$port/$f")
  [[ $code == 200 ]] || { echo "unauthenticated /$f returned $code (should be public)" >&2; exit 1; }
done

# Issue an enrollment token through the admin socket (gateway enroll)
enroll_out=$(env "${envs[@]}" "$bin"/gateway enroll --admin --label selftest)
echo "$enroll_out"
url=$(grep -o "http://localhost:$port/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out")
url=${url/\#token=/#selftest\&token=}

status=0
# 1. Register -> log out -> log in -> video -> input round trip -> release_all (#selftest), with the browser in English;
#    the page must be in English, and switching the HUD "Language" select to Japanese and back to auto must change the
#    texts without reconnecting
# 2. Then, with iPhone-like touch emulation, check that taps, drags and text input (Latin letters, committed Japanese,
#    Backspace/Enter without code) reach the mock and are echoed. A change of the hash alone does not reload the page,
#    so ?touch is added
# 3. Repeat 2 with behaviours possible in Safari injected (an exception from setPointerCapture, buttons=0 for touch)
#    (changed with Y2_TOUCH_FAULTS; empty for no injection)
#    Then Japanese input (input field position, composition text, the notice when the host input source was switched
#    back. 2026-12-19)
# 4. Keep Chrome connected and waiting, send TERM to the gateway and check the shutdown
gw_pid=${pids[-1]}
faults=${Y2_TOUCH_FAULTS-capture-throws,buttons-zero}
# host keyboard layout: -host-layout jp is configured and the mock reports none -> "jp config false"
# -clipboard: clipboard sharing with the mock (text, image, files both ways, downloads, device restriction, notices in
# English and Japanese) and the secure input / capture_closed notices (2026-12-19)
"$bin"/selftest-cdp -chrome "$chrome" -url "$url" -lang en -lang-switch -text-methods ibus,clipboard -ime -clipboard -touch-url "http://localhost:$port/?touch#selftest-touch" \
  -touch-faults "$faults" -timeout "${secs}s" -linger 10s -expect-layout "jp config false" \
  ${Y2_HUD_SHOTS:+-hud-shots "$Y2_HUD_SHOTS"} \
  >"$tmp/cdp.log" 2>&1 &
cdp_pid=$!
tail -n +1 -f "$tmp/cdp.log" --pid "$cdp_pid" &
tail_pid=$!
term_checked=0
mock_ra_before=0
mock_lines_before=0
for _ in $(seq 1 $((secs * 5))); do
  if grep -q '^SELFTEST-CDP checks done' "$tmp/cdp.log"; then
    echo "--- sending TERM to the gateway (Chrome stays connected)"
    mock_ra_before=$(grep -c 'release_all received' "$tmp/mock.log" || true)
    mock_lines_before=$(wc -l <"$tmp/mock.log")
    kill -TERM "$gw_pid"
    for _ in $(seq 1 50); do kill -0 "$gw_pid" 2>/dev/null || break; sleep 0.1; done
    term_checked=1
    break
  fi
  kill -0 "$cdp_pid" 2>/dev/null || break
  sleep 0.2
done
wait "$cdp_pid" || status=$?
wait "$tail_pid" 2>/dev/null || true

# Shutdown on TERM: statistics, disconnect and release_all are logged before the process exits
if ((status == 0)); then
  if ((term_checked == 0)); then
    echo "could not get to the TERM check" >&2
    status=1
  elif kill -0 "$gw_pid" 2>/dev/null; then
    echo "the gateway has not exited 5 seconds after TERM" >&2
    status=1
  else
    after=$(sed -n '/shutting down; closing connected sessions/,$p' "$tmp/gateway.log")
    for want in 'session statistics' 'release_all sent' 'client disconnected' 'sessions closed'; do
      if grep -q "$want" <<<"$after"; then
        echo "  ✔ [TERM] $want"
      else
        echo "  ✘ [TERM] $want is not logged" >&2
        status=1
      fi
    done
    grep -E 'release_all sent' <<<"$after" | sed -E 's/.*(reason=("[^"]*"|[^ ]+)).*/    release_all reason: \1/'
    mock_after=$(tail -n "+$((mock_lines_before + 1))" "$tmp/mock.log")
    if (($(grep -c 'release_all received' "$tmp/mock.log" || true) > mock_ra_before)); then
      echo "  ✔ [TERM] the mock received release_all (before IPC closed)"
    elif grep -qE 'video output stopped.*(broken pipe|connection reset)' <<<"$mock_after" && grep -q '^RELEASE_ALL (IPC closed)' <<<"$mock_after"; then
      # The gateway closed right after sending it, and the mock was just sending a picture: a failed send closes its
      # side before the rest is read (ipc/conn.go), and a helper then releases everything by itself
      echo "  ✔ [TERM] the mock released everything when IPC closed (it was sending a picture at that moment)"
    else
      head -n 20 <<<"$mock_after" >&2
      echo "  ✘ [TERM] the mock did not receive release_all" >&2
      status=1
    fi
  fi
fi

if ((status == 0)); then
  # The name of a client exception reaches the gateway over the control channel and is logged (with capture-throws)
  if [[ ,$faults, == *,capture-throws,* ]]; then
    if grep -q 'msg="exception in client input handling" .*where=setPointerCapture name=NotFoundError' "$tmp/gateway.log"; then
      echo "  ✔ [exception] the NotFoundError of setPointerCapture is in the gateway log"
    else
      echo "  ✘ [exception] the setPointerCapture exception is not in the gateway log" >&2
      status=1
    fi
  fi
  # Text input paths (logged only with -debug; the input content is not logged)
  for want in keydown keyup compositionend beforeinput.insertText beforeinput.deleteContentBackward beforeinput.insertLineBreak; do
    if grep -q "msg=\"input path\" .* src=$want\b" "$tmp/gateway.log"; then
      echo "  ✔ [path] src=$want was logged"
    else
      echo "  ✘ [path] src=$want is not logged" >&2
      status=1
    fi
  done
  # The input path log must not contain what was typed (the Japanese words are the test input of selftest-cdp)
  # A random identifier may contain "abc" by chance (session=55dabcb8d9547303)
  no_ids() { sed -E 's/\b[0-9a-f]{8,}\b//g' "$@"; }
  if grep 'msg="input path"' "$tmp/gateway.log" | no_ids | grep -E '日本語|かな|KeyZ|abc' >/dev/null; then
    echo "  ✘ [path] the input path log contains the typed content" >&2
    status=1
  fi
  # Clipboard sharing leaves no content and no file names in the gateway log or the audit log (the markers are in the
  # test data of selftest-cdp -clipboard), and the audit log counts completed transfers only
  if grep -qF -e y2clipTEXTmarker -e y2clipFILEmarker "$tmp/gateway.log" "$tmp/state/y2-remote/audit.log"; then
    echo "  ✘ [clipboard] the gateway log or the audit log contains clipboard content or file names" >&2
    status=1
  else
    echo "  ✔ [clipboard] no clipboard content or file names in the gateway log and the audit log"
  fi
  # Japanese input (J1, added 2026-12-22): a reading typed on the own keyboard (kisyadann, kana きしゃだん; see
  # gateway/cmd/selftest-cdp/ja.go) reaches the gateway's conversion only: it is in neither log nor the diagnostics,
  # and the conversion logged the loading of its dictionary
  if grep -qF -e kisyadann -e きしゃだん "$tmp/gateway.log" "$tmp/state/y2-remote/audit.log" "$tmp/state/y2-remote/diag.jsonl" 2>/dev/null; then
    echo "  ✘ [ja] a reading of the Japanese input is in the gateway log, the audit log or the diagnostics" >&2
    status=1
  elif ! grep -qE 'msg="Japanese conversion dictionary loaded" .*words=[1-9][0-9]{5,}' "$tmp/gateway.log"; then
    echo "  ✘ [ja] the conversion dictionary was not loaded" >&2
    status=1
  else
    echo "  ✔ [ja] the conversion dictionary was loaded, and no reading is in the logs or the diagnostics"
  fi
  # Input diagnostics (added 2026-12-22): "Save diagnostics" kept the kinds of the last events (0600, next to the audit
  # log), never what was typed (zq7diag is typed right before saving, the others earlier in the test)
  diagf=$tmp/state/y2-remote/diag.jsonl
  if [[ ! -f $diagf ]]; then
    echo "  ✘ [diag] no diagnostics file" >&2
    status=1
  elif [[ $(stat -c %a "$diagf") != 600 ]]; then
    echo "  ✘ [diag] the diagnostics file is not 0600" >&2
    status=1
  elif ! grep -qE '"type":"(beforeinput|keydown)"' "$diagf" || ! grep -qE '"server_web":"[0-9a-f]{8}"' "$diagf"; then
    echo "  ✘ [diag] the diagnostics file has no events or no web version" >&2
    status=1
  elif ! grep -qE '"views":\[\{"kind":"now","at":[0-9.]+,"inner_w":[1-9][0-9.]*,"inner_h":[1-9]' "$diagf"; then
    echo "  ✘ [diag] the diagnostics file has no view of the page's geometry (J-c)" >&2
    status=1
  elif ! grep -qE '"connection":\[.*"state":"signaling_open".*"state":"connected"' "$diagf"; then
    echo "  ✘ [diag] the diagnostics file does not have the steps of connecting" >&2
    status=1
  elif no_ids "$diagf" | grep -E 'zq7diag|日本|abc' >/dev/null; then
    echo "  ✘ [diag] the diagnostics file contains typed text" >&2
    status=1
  else
    echo "  ✔ [diag] the diagnostics file (0600) has the events, the web version and the page's geometry, and no typed text"
  fi
  # Disconnect reasons (added 2026-12-15): client_connected / client_disconnected in the audit log come in pairs, and
  # the reasons of the "Reconnect" button, leaving the page (reload) and stopping the gateway (TERM) are recorded
  echo "--- connection records in the audit log (start, end, reason, duration)"
  python3 - "$tmp/state/y2-remote/audit.log" <<'PY' || status=1
import json, sys
recs = [json.loads(l) for l in open(sys.argv[1])]
conns = {r["conn"]: r for r in recs if r["event"] == "client_connected"}
ends = [r for r in recs if r["event"] == "client_disconnected"]
ok = True
for r in ends:
    print("  %s start %s end %s (%.1f s) reason %s (gateway detected %s, WebSocket %s, WebRTC %s, ICE %s, connect reason %s, last event %s)" % (
        r["conn"], r["started"][11:23], r["ended"][11:23], r["duration_s"], r["reason"], r["gateway_reason"] or "none",
        r.get("ws_close_code", "-"), r["peer_state"] or "-", r["ice_state"] or "-", r.get("connect_reason", "-"), r.get("last_client_event", "-")))
    if r["conn"] not in conns:
        print("  ✘ [reason] connection %s has no start record" % r["conn"], file=sys.stderr)
        ok = False
    for k in ("session", "started", "ended", "duration_s", "reason"):
        if k not in r:
            print("  ✘ [reason] %s has no %s" % (r["conn"], k), file=sys.stderr)
            ok = False
reasons = {r["reason"] for r in ends}
for want, name in (("client:reconnect", "the \"Reconnect\" button"), ("client:pagehide", "leaving the page (reload, navigation)"), ("gateway_shutdown", "stopping the gateway")):
    if want in reasons:
        print("  ✔ [reason] the disconnect by %s was recorded as %s" % (name, want))
    else:
        print("  ✘ [reason] the disconnect by %s (%s) is not recorded: %s" % (name, want, sorted(reasons)), file=sys.stderr)
        ok = False
for bad in ("unknown", "ws_error"):
    if bad in reasons:
        # ws_error: a connection that ended at once, e.g. reconnecting while leaving the page (visibilitychange after pagehide)
        print("  ✘ [reason] there is a disconnect with reason %s" % bad, file=sys.stderr)
        ok = False
# Connect reasons and page visibility changes (client_event; the name is the client_event's name)
names = {r.get("name") for r in recs if r["event"] == "client_event"}
for want in ("connect_initial", "connect_reconnect", "page_hidden", "page_visible"):
    if want in names:
        print("  ✔ [reason] client_event %s in the audit log" % want)
    else:
        print("  ✘ [reason] no client_event %s in the audit log: %s" % (want, sorted(names)), file=sys.stderr)
        ok = False
sys.exit(0 if ok else 1)
PY
  # Input counts (added 2026-12-18): the sums of input (counts and characters per path) on the disconnect lines match
  # the input the mock helper received. The audit log must not contain input content (committed text, the text of the
  # field that sends keystrokes)
  echo "--- input counts in the audit log (sums of input on the disconnect lines vs. the mock helper's record)"
  python3 - "$tmp/state/y2-remote/audit.log" "$tmp/mock.log" "$tmp/cdp.log" <<'PY' || status=1
import json, re, sys
raw = open(sys.argv[1]).read()
recs = [json.loads(l) for l in raw.splitlines()]
tot = {}
for r in recs:
    if r["event"] == "client_disconnected":
        for k, v in r.get("input", {}).items():
            tot[k] = tot.get(k, 0) + v
print("  sums on the disconnect lines:", json.dumps(tot, ensure_ascii=False))
ex = max((r for r in recs if r["event"] == "client_disconnected"), key=lambda r: sum(r.get("input", {}).values()), default=None)
if ex:
    print("  example disconnect line:", json.dumps(ex, ensure_ascii=False))
ex = next((r for r in recs if r["event"] == "text_method" and r.get("previous")), None)
if ex:
    print("  example switch line:", json.dumps(ex, ensure_ascii=False))
mock = open(sys.argv[2]).read().splitlines()
keys_down = sum(1 for l in mock if re.match(r"^KEY \S+ down", l))
texts = {"ibus": [0, 0], "clipboard": [0, 0]}
contents = set()
for l in mock:
    m = re.match(r'^TEXT #\d+ (".*") method=(\w+)$', l)
    if m:
        t = json.loads(m.group(1))
        texts[m.group(2)][0] += 1
        texts[m.group(2)][1] += len(t)
        if len(t) >= 2:
            contents.add(t)
buttons = 0
prev = 0
names = {"left": 1, "right": 2, "middle": 4, "back": 8, "forward": 16}
for l in mock:
    m = re.match(r"^BUTTON #\d+ .* buttons=(.*)$", l)
    if m:
        cur = 0
        for n in re.findall(r"[a-z]+", m.group(1)):
            cur |= names.get(n, 0)
        buttons += bin(cur & ~prev).count("1")
        prev = cur
    elif l.startswith("RELEASE_ALL"):
        prev = 0
wheels = sum(1 for l in mock if l.startswith("WHEEL "))
ok = True
def check(name, got, want):
    global ok
    if got == want:
        print("  ✔ [counts] %s %d" % (name, got))
    else:
        print("  ✘ [counts] %s does not match: audit log %d, mock helper %d" % (name, got, want), file=sys.stderr)
        ok = False
check("committed texts (IBus)", tot.get("text_ibus", 0), texts["ibus"][0])
check("committed characters (IBus)", tot.get("text_ibus_chars", 0), texts["ibus"][1])
check("committed texts (clipboard)", tot.get("text_clipboard", 0), texts["clipboard"][0])
check("committed characters (clipboard)", tot.get("text_clipboard_chars", 0), texts["clipboard"][1])
check("button presses", tot.get("buttons", 0), buttons)
check("wheel", tot.get("wheels", 0), wheels)
# The field that sends keystrokes: only the number of sends (keyfield_sends) is recorded, not the character and key
# counts (2026-12-18). The number of sends must match the client's "SELFTEST keyfield ok" lines. Each send types
# "aB@:_" and Enter (8 presses). One more send is stopped on its way by a page zoom (selftest-cdp pagehold.go): it types
# only 9s, and nothing else does, so the mock helper's record tells how many were pressed
cdp = open(sys.argv[3]).read().splitlines()
sends_ok = sum(1 for l in cdp if "SELFTEST keyfield ok" in l)
sends_stopped = sum(1 for l in cdp if "✔ [page zoom] sending a password stops" in l)
stopped_keys = sum(1 for l in mock if l.startswith("KEY Digit9 down"))
if (sends_stopped > 0) != (stopped_keys > 0) or stopped_keys >= 128 * max(1, sends_stopped):
    print("  ✘ [counts] %d sends of the keystroke field were stopped, with %d keys pressed" % (sends_stopped, stopped_keys), file=sys.stderr)
    ok = False
check("sends of the keystroke field", tot.get("keyfield_sends", 0), sends_ok + sends_stopped)
if sends_ok < 1:
    print("  ✘ [counts] no sends of the keystroke field", file=sys.stderr)
    ok = False
check("keys (presses, excluding the keystroke field)", tot.get("keys", 0), keys_down - 8 * sends_ok - stopped_keys)
bad_keys = sorted({k for r in recs for k in r.get("input", {}) if k.startswith("keyfield") and k != "keyfield_sends"})
if bad_keys or "keyfield_keys" in raw or "keyfield_chars" in raw:
    print("  ✘ [counts] the audit log has key or character counts of the keystroke field: %s" % bad_keys, file=sys.stderr)
    ok = False
else:
    print("  ✔ [counts] the audit log has no key or character counts of the keystroke field (only keyfield_sends)")
if tot.get("text_unknown", 0):
    print("  ✘ [counts] there is committed text with an unknown method: %d" % tot["text_unknown"], file=sys.stderr)
    ok = False
# Random identifiers and times (hex IDs, hashes, addresses) are left out: a short test text such as "abc" can appear
# in them by chance
ids = {"conn", "session", "remote", "time", "started", "ended", "fingerprint", "credential", "token"}
scan = "\n".join(json.dumps({k: v for k, v in r.items() if k not in ids}, ensure_ascii=False) for r in recs)
leaked = [c for c in contents | {"aB@:_"} if c in scan or json.dumps(c)[1:-1] in scan]
if leaked:
    print("  ✘ [counts] the audit log contains input content (%d items)" % len(leaked), file=sys.stderr)
    ok = False
else:
    print("  ✔ [counts] the audit log contains no input content (%d distinct committed texts, the keystroke field's text)" % len(contents))
methods = [r["previous"] + "->" + r["method"] for r in recs if r["event"] == "text_method"]
if "ibus->clipboard" in methods:
    print("  ✔ [counts] switching the text method was recorded with times: %s" % " ".join(methods))
else:
    print("  ✘ [counts] the text method switch (ibus->clipboard) is not in the audit log: %s" % methods, file=sys.stderr)
    ok = False
sys.exit(0 if ok else 1)
PY
fi

echo "--- the mock helper's record (release_all and input counts)"
grep -E 'RELEASE_ALL|release_all' "$tmp/mock.log" || true
grep -oE '^(MOTION|BUTTON|WHEEL|KEY|TEXT)' "$tmp/mock.log" | sort | uniq -c || true
echo "--- the gateway's DataChannel records (accepted and first message; counts per label)"
grep -E 'msg="(DataChannel accepted|first DataChannel message received)"' "$tmp/gateway.log" | sed -E 's/.*msg="([^"]+)".* label=([a-z]+).*/\1 \2/' | sort | uniq -c || true
echo "--- events in the audit log"
if [[ -f $tmp/state/y2-remote/audit.log ]]; then
  python3 -c 'import json,sys; [print(json.loads(l)["event"]) for l in open(sys.argv[1])]' "$tmp/state/y2-remote/audit.log" | sort | uniq -c
  python3 -c '
import json, sys
for l in open(sys.argv[1]):
    e = json.loads(l)
    if e["event"] == "dtls_connected":
        print("DTLS fingerprint check: match=%s session=%s remote=%s..." % (e["match"], e["session"], e["remote_fingerprint"][:23]))
' "$tmp/state/y2-remote/audit.log"
  stat -c 'audit log %a %n' "$tmp/state/y2-remote/audit.log"
  stat -c 'credentials %a %n' "$tmp/config/y2-remote/credentials/localhost.json"
fi
if ((status != 0)); then
  echo "--- gateway log" >&2
  grep -v 'level=DEBUG' "$tmp/gateway.log" | tail -n 40 >&2
  echo "result: FAILED" >&2
  exit "$status"
fi

# ---- Direct TLS setup ----
# The RP ID is a domain shared by all hosts, the allowed Host a host name under it, and the Origin has the listen port.
# Names are resolved with Chrome's --host-resolver-rules; the self-signed certificate is accepted by its public key
# hash (--ignore-certificate-errors-spki-list)
echo "=== direct TLS setup"
tls_port=${Y2_SELFTEST_TLS_PORT:-$((port + 10))}
tls_ice=$((tls_port + 1))
rp=rd.y2-selftest.test
host=host1.$rp
t2=$tmp/tls
mkdir -p "$t2/certs"
mkdir -m 700 "$t2/run"
envs2=(XDG_RUNTIME_DIR="$t2/run" XDG_CONFIG_HOME="$t2/config" XDG_STATE_HOME="$t2/state")
spki1=$("$bin"/selftest-cdp gencert -dir "$t2/certs" -name "*.$rp" -serial 1)
# The direct TLS mock acts as "a helper without IBus": the only text method is the clipboard. It reports the host
# layout jp, and the gateway has no host-layout, so the layout found on the host is used ("jp helper false")
env "${envs2[@]}" "$bin"/mockhelper -text-methods clipboard -host-layout jp >"$t2/mock.log" 2>&1 &
pids+=($!)
env "${envs2[@]}" "$bin"/gateway -dev-selftest -config none -web web -listen "127.0.0.1:$tls_port" -ice-port "$tls_ice" -rp-id "$rp" -allow-host "$host" \
  -tls-cert "$t2/certs/fullchain.pem" -tls-key "$t2/certs/privkey.pem" -clipboard-to-host text -clipboard-to-client none >"$t2/gateway.log" 2>&1 &
pids+=($!)
# Succeeds only when the certificate with the given public key is served (-k skips the CA check; the public key is pinned)
curl_tls() {
  local pin=$1
  shift
  curl -fsS -k --pinnedpubkey "sha256//$pin" --resolve "$host:$tls_port:127.0.0.1" "$@"
}
for _ in $(seq 1 50); do
  curl_tls "$spki1" -o /dev/null "https://$host:$tls_port/" 2>/dev/null && break
  sleep 0.2
done
tls_ok() { echo "  ✔ [TLS] $1"; }
tls_ng() {
  echo "  ✘ [TLS] $1" >&2
  status=1
}
if grep -q "origins=\[https://$host:$tls_port\]" "$t2/gateway.log"; then
  tls_ok "the allowed Origin is https://$host:$tls_port (with the listen port)"
else
  tls_ng "the allowed Origin does not have the listen port"
fi
if curl_tls "$spki1" "https://$host:$tls_port/" | grep -q 'login.js'; then
  tls_ok "unauthenticated, only the login page (HTTPS)"
else
  tls_ng "cannot get the login page over HTTPS"
fi
enroll_out=$(env "${envs2[@]}" "$bin"/gateway enroll --admin --label selftest-tls)
url=$(grep -o "https://$host:$tls_port/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out" || true)
if [[ -z $url ]]; then
  tls_ng "no enrollment URL was issued at https://$host:$tls_port/: $enroll_out"
else
  url=${url/\#token=/#selftest\&token=}
  # The direct TLS gateway restricts clipboard sharing to text towards the host: the other kinds are "disabled by the
  # server" in the client and the gateway rejects them even when the device claims to allow them
  "$bin"/selftest-cdp -chrome "$chrome" -url "$url" -lang en -text-methods clipboard -timeout "${secs}s" -expect-layout "jp helper false" \
    -clipboard-server "to_host=text to_client=" -chrome-arg "--host-resolver-rules=MAP $host 127.0.0.1" -chrome-arg "--ignore-certificate-errors-spki-list=$spki1" ||
    tls_ng "the browser check (enrollment, login, video, input round trip) failed"
fi
if [[ -f $t2/state/y2-remote/audit.log ]] && grep -q '"event":"login_success"' "$t2/state/y2-remote/audit.log"; then
  tls_ok "login_success in the audit log (credentials in the file for RP ID $rp)"
  stat -c '    credentials %a %n' "$t2/config/y2-remote/credentials/$rp.json"
else
  tls_ng "no login_success in the audit log"
fi

# Certificate reloading: like the certificate renewal mechanism, replace key, then certificate, with rename
spki2=$("$bin"/selftest-cdp gencert -dir "$t2/certs" -name "*.$rp" -serial 2 -stage key)
sleep 1.2
if curl_tls "$spki1" -o /dev/null "https://$host:$tls_port/"; then
  tls_ok "while only the key was replaced (mismatched pair), the old certificate stayed in use"
else
  tls_ng "the old certificate is not used while the pair is mismatched"
fi
log_has() {
  if grep -q "$1" "$t2/gateway.log"; then tls_ok "$2"; else tls_ng "$2 (not in the log)"; fi
}
log_has 'cannot use the updated certificate' "warned about the mismatched pair"
"$bin"/selftest-cdp gencert -dir "$t2/certs" -name "*.$rp" -stage cert
sleep 1.2
if curl_tls "$spki2" -o /dev/null "https://$host:$tls_port/"; then
  tls_ok "once the certificate was replaced too, the new certificate was used without a restart"
else
  tls_ng "did not switch to the new certificate"
fi
log_has 'certificate reloaded' "logged the reload"

if ((status != 0)); then
  echo "--- gateway log (direct TLS)" >&2
  tail -n 40 "$t2/gateway.log" >&2
fi

# ---- Idle disconnect (2026-12-19) ----
# With a gateway with short times (-idle-timeout 12s, -idle-warn 5s), check the warning, its cancellation by activity
# during the warning, the disconnect, and the disconnect reason (idle) in the audit log. Input is pointer moves only.
# Run once with the browser in English and once in Japanese (the warning and the reason must be in that language)
echo "=== idle disconnect"
idle_port=${Y2_SELFTEST_IDLE_PORT:-$((port + 20))}
t3=$tmp/idle
mkdir -p "$t3"
mkdir -m 700 "$t3/run"
envs3=(XDG_RUNTIME_DIR="$t3/run" XDG_CONFIG_HOME="$t3/config" XDG_STATE_HOME="$t3/state")
# The idle mock reports the host layout jp while the gateway is configured with us: the mismatch is shown to the
# client and logged ("us config true"). It reports the platform macos, so the client's key row has the Mac labels
# (checked with -expect-keyrow; no input is sent)
env "${envs3[@]}" "$bin"/mockhelper -host-layout jp -platform macos >"$t3/mock.log" 2>&1 &
pids+=($!)
env "${envs3[@]}" "$bin"/gateway -dev-selftest -config none -web web -listen "127.0.0.1:$idle_port" -ice-port "$((idle_port + 1))" -idle-timeout 12s -idle-warn 5s -host-layout us \
  >"$t3/gateway.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 50); do
  curl -fsS -o /dev/null -H "Host: localhost:$idle_port" "http://127.0.0.1:$idle_port/" 2>/dev/null && break
  sleep 0.2
done
idle_ok() { echo "  ✔ [idle] $1"; }
idle_ng() {
  echo "  ✘ [idle] $1" >&2
  status=1
}
idle_langs=(en ja)
for lang in "${idle_langs[@]}"; do
  echo "--- idle disconnect, browser language $lang"
  enroll_out=$(env "${envs3[@]}" "$bin"/gateway enroll --admin --label "selftest-idle-$lang")
  url=$(grep -o "http://localhost:$idle_port/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out" || true)
  if [[ -z $url ]]; then
    idle_ng "no enrollment URL was issued ($lang)"
    continue
  fi
  url=${url/\#token=/#selftest\&video\&token=}
  "$bin"/selftest-cdp -chrome "$chrome" -url "$url" -video-only -idle -lang "$lang" -timeout "${secs}s" -expect-layout "us config true" \
    -expect-keyrow "macos us ControlLeft,AltLeft,MetaLeft,ShiftLeft" ||
    idle_ng "the browser check (warning, cancellation, disconnect) failed ($lang)"
done
if grep -q 'level=WARN msg="host-layout differs from the host' "$t3/gateway.log"; then
  echo "  ✔ [layout] the gateway logged that host-layout (us) differs from the host's layout (jp)"
else
  idle_ng "no warning in the gateway log for host-layout differing from the host's layout"
fi
n=$(grep -c 'msg="disconnecting due to inactivity"' "$t3/gateway.log" || true)
if ((n == ${#idle_langs[@]})); then
  idle_ok "the gateway disconnected for inactivity ($n times)"
else
  idle_ng "the gateway log has $n idle disconnects, expected ${#idle_langs[@]}"
fi
python3 - "$t3/state/y2-remote/audit.log" "${#idle_langs[@]}" <<'PY' || status=1
import json, sys
recs = [json.loads(l) for l in open(sys.argv[1])]
ends = [r for r in recs if r["event"] == "client_disconnected"]
want = int(sys.argv[2])
ok = len(ends) == want and all(r["reason"] == "idle" and r["gateway_reason"] == "idle" for r in ends)
for r in ends:
    print("    disconnect line: reason=%s gateway_reason=%s duration %.1f s input=%s" % (r["reason"], r["gateway_reason"], r["duration_s"], json.dumps(r.get("input"))))
if ok:
    print("  ✔ [idle] the disconnect reason in the audit log is idle (%d connections)" % want)
else:
    print("  ✘ [idle] expected %d disconnects with reason idle in the audit log" % want, file=sys.stderr)
sys.exit(0 if ok else 1)
PY
if ((status != 0)); then
  echo "--- gateway log (idle disconnect)" >&2
  grep -v 'level=DEBUG' "$t3/gateway.log" | tail -n 30 >&2
fi

# ---- No picture (2026-12-20) ----
# The notice in the middle of the client when no picture comes: screen (the mock helper starts screen sharing but sends
# no frame, as a host whose screen gives nothing), permission, display_off and failed (the same, and the mock helper
# tells the reason) and helper (the gateway runs without a helper). In English only
echo "=== no picture"
nv_port=${Y2_SELFTEST_NOVIDEO_PORT:-$((port + 30))}
nv_ok() { echo "  ✔ [no picture] $1"; }
nv_ng() {
  echo "  ✘ [no picture] $1" >&2
  status=1
}
for kind in screen permission display_off failed helper; do
  t4=$tmp/novideo-$kind
  mkdir -p "$t4"
  mkdir -m 700 "$t4/run"
  envs4=(XDG_RUNTIME_DIR="$t4/run" XDG_CONFIG_HOME="$t4/config" XDG_STATE_HOME="$t4/state")
  if [[ $kind != helper ]]; then
    reason=$kind
    [[ $kind == screen ]] && reason=
    env "${envs4[@]}" "$bin"/mockhelper -no-frames -no-picture "$reason" >"$t4/mock.log" 2>&1 &
    pids+=($!)
  fi
  env "${envs4[@]}" "$bin"/gateway -dev-selftest -config none -web web -listen "127.0.0.1:$nv_port" -ice-port "$((nv_port + 1))" \
    >"$t4/gateway.log" 2>&1 &
  gw_pid=$!
  pids+=("$gw_pid")
  for _ in $(seq 1 50); do
    curl -fsS -o /dev/null -H "Host: localhost:$nv_port" "http://127.0.0.1:$nv_port/" 2>/dev/null && break
    sleep 0.2
  done
  enroll_out=$(env "${envs4[@]}" "$bin"/gateway enroll --admin --label "selftest-novideo-$kind")
  url=$(grep -o "http://localhost:$nv_port/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out" || true)
  if [[ -z $url ]]; then
    nv_ng "no enrollment URL was issued ($kind)"
  else
    url=${url/\#token=/#selftest\&video\&token=}
    if "$bin"/selftest-cdp -chrome "$chrome" -url "$url" -video-only -expect-no-video "$kind" -lang en -timeout "${secs}s"; then
      nv_ok "the client showed the $kind notice"
    else
      nv_ng "the client did not show the $kind notice"
      grep -v 'level=DEBUG' "$t4/gateway.log" | tail -n 20 >&2
    fi
  fi
  # the next case uses the same port: stop this gateway (and the mock helper) first
  kill "$gw_pid" 2>/dev/null || true
  wait "$gw_pid" 2>/dev/null || true
  if [[ $kind != helper ]]; then
    kill "${pids[-2]}" 2>/dev/null || true
    wait "${pids[-2]}" 2>/dev/null || true
  fi
done

echo "=== big keys (ran beside the checks above)"
wait "$big_pid" || status=1
cat "$tmp/big.log"
echo "=== interruptions of the connection (ran beside the checks above)"
wait "$int_pid" || status=1
wait "$intwin_pid" || status=1
cat "$tmp/interrupt.log" "$tmp/interrupt-windows.log"
echo "=== a helper that is trusted less (ran beside the checks above)"
wait "$low_pid" || status=1
cat "$tmp/low-trust.log"
echo "=== the sound of the host (ran beside the checks above)"
wait "$sound_pid" || status=1
cat "$tmp/sound.log"
echo "=== the own keyboard by itself (ran beside the checks above)"
wait "$autokbd_pid" || status=1
cat "$tmp/autokbd.log"
echo "=== the practice page (ran beside the checks above)"
wait "$practice_pid" || status=1
cat "$tmp/practice.log"
echo "=== a terminal in the page (ran beside the checks above)"
wait "$term_pid" || status=1
cat "$tmp/terminal.log"
echo "=== every control within reach (ran beside the checks above)"
wait "$reach_pid" || status=1
cat "$tmp/reach.log"
wait "$reach2_pid" || status=1
cat "$tmp/reach2.log"

if ((status == 0)); then echo "result: OK"; else echo "result: FAILED" >&2; fi
exit "$status"
