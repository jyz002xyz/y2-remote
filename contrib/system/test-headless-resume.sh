#!/usr/bin/env bash
# Unit tests for contrib/system/headless-resume.sh (the decision to resume the headless session) and
# scripts/is-headless-session.sh (the decision to start helper-linux). logind (loginctl) and systemctl are faked; the
# real system is not touched.
# Usage: ./contrib/system/test-headless-resume.sh (not as root)
set -uo pipefail
export Y2_RESUME_TEST=1
cd "$(dirname "$0")/../.." || exit 1
root=$(pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/y2-resume-test.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
fail=0

# fake loginctl: returns the lines "ID UID USER SEAT TYPE CLASS STATE" in $FAKE/sessions
cat >"$tmp/loginctl" <<'F'
#!/usr/bin/env bash
db=$FAKE/sessions
case $1 in
  list-sessions) awk '{print $1, $2, $3, $4}' "$db" ;;
  show-user)
    awk -v u="$2" '$3 == u {printf "%s ", $1}' "$db"
    echo
    ;;
  show-session)
    sid=$2
    prop=$4
    line=$(awk -v s="$sid" '$1 == s' "$db")
    [[ -n $line ]] || exit 1
    read -r _ _ _ seat type class state <<<"$line"
    [[ $seat == - ]] && seat=
    case $prop in Type) echo "$type" ;; Class) echo "$class" ;; State) echo "$state" ;; Seat) echo "$seat" ;; esac
    ;;
esac
F
# fake systemctl: $FAKE/enabled (enabled if present), $FAKE/active (ActiveState). start records into $FAKE/starts and
# makes it active.
# If $FAKE/fail contains a number N, the first N starts fail and leave it failed (when GDM refuses).
# If $FAKE/limited exists, start is refused while failed (systemd's start limit; cleared by reset-failed)
cat >"$tmp/systemctl" <<'F'
#!/usr/bin/env bash
case $1 in
  is-enabled) [[ -e $FAKE/enabled ]] ;;
  show) cat "$FAKE/active" 2>/dev/null || echo inactive ;;
  reset-failed)
    echo "reset-failed" >>"$FAKE/calls"
    rm -f "$FAKE/limited"
    echo inactive >"$FAKE/active"
    ;;
  start)
    if [[ -e $FAKE/limited ]]; then
      echo "start-refused" >>"$FAKE/calls"
      exit 1
    fi
    sleep 0.2
    echo "$2" >>"$FAKE/starts"
    n=$(cat "$FAKE/fail" 2>/dev/null || echo 0)
    if ((n > 0)); then
      echo $((n - 1)) >"$FAKE/fail"
      echo failed >"$FAKE/active"
    else
      echo active >"$FAKE/active"
    fi
    ;;
esac
F
chmod +x "$tmp/loginctl" "$tmp/systemctl"

# setup: $1=session lines (separated by ;), $2=enabled (1/0), $3=ActiveState
setup() {
  export FAKE=$tmp/case
  rm -rf "$FAKE"
  mkdir -p "$FAKE/state"
  tr ';' '\n' <<<"$1" | sed '/^$/d' >"$FAKE/sessions"
  [[ $2 == 1 ]] && touch "$FAKE/enabled"
  echo "$3" >"$FAKE/active"
}
run_resume() {
  LOGINCTL="$tmp/loginctl" SYSTEMCTL="$tmp/systemctl" STATE_DIR="$FAKE/state" SETTLE=${SETTLE:-0} \
    VERIFY=0 RETRY_WAIT=0 "$root/contrib/system/headless-resume.sh" alice 2>>"$FAKE/log"
}
starts() { [[ -f $FAKE/starts ]] && wc -l <"$FAKE/starts" || echo 0; }
check() { # $1=name, $2=expected number of starts
  local n
  n=$(starts)
  if [[ $n == "$2" ]]; then
    echo "ok   $1 (started $n times)"
  else
    echo "FAIL $1: started $n times (expected $2)" >&2
    sed 's/^/    /' "$FAKE/log" >&2
    fail=1
  fi
}

seat0="2 1000 alice seat0 wayland user active"
ssh="3 1000 alice - tty user active"
mgr="1 1000 alice - unspecified manager active"
other="9 1001 bob seat0 wayland user active"

setup "$seat0;$ssh;$mgr" 1 inactive; run_resume
check "logged in on seat0 (active): do not start" 0
setup "2 1000 alice seat0 wayland user online;$ssh" 1 inactive; run_resume
check "seat0 session online (lock screen etc.): do not start" 0
setup "2 1000 alice seat0 x11 user active" 1 inactive; run_resume
check "X11 sessions count too" 0
setup "$ssh;$mgr;$other" 1 inactive; run_resume
check "no local session (only SSH and another user) and the unit is stopped: start" 1
setup "2 1000 alice seat0 wayland user closing;$ssh" 1 inactive; run_resume
check "a session in the middle of logging out (closing) is not counted: start" 1
setup "" 1 failed; run_resume
check "no sessions at all and the unit is failed: start" 1
setup "$ssh" 1 active; run_resume
check "the headless session unit is running: do not start" 0
setup "$ssh" 1 activating; run_resume
check "the unit is activating: do not start" 0
setup "$ssh" 0 inactive; run_resume
check "the unit is disabled (e.g. after teardown): do not start" 0
setup "5 1000 alice - wayland user active" 1 inactive; run_resume
check "another headless (seatless) session is running: do not start" 0
if grep -q '^<5>' "$tmp/case/log" 2>/dev/null; then
  echo "FAIL a notice was logged although nothing was done" >&2
  fail=1
fi

# nothing is logged when nothing was done; notice only when it started
setup "$seat0" 1 inactive; run_resume
if [[ -s $FAKE/log ]]; then
  echo "FAIL logged although nothing was done: $(cat "$FAKE/log")" >&2
  fail=1
else
  echo "ok   nothing is logged when nothing was done"
fi
setup "$ssh" 1 inactive; run_resume
if grep -q '^<5>.*started the headless session' "$FAKE/log"; then echo "ok   a start is logged at notice"; else
  echo "FAIL no start log" >&2
  fail=1
fi

# even when started concurrently by a burst of changes, it starts once (serialized with flock; the later ones see
# the unit active and do not start)
setup "$ssh" 1 inactive
for _ in 1 2 3 4; do SETTLE=0.1 run_resume & done
wait
check "started 4 times concurrently, but only one start" 1

# repetition limit: hold off after 3 starts in the last 10 minutes; records older than 10 minutes are not counted
setup "$ssh" 1 inactive
now=$(date +%s)
printf '%s\n' $((now - 100)) $((now - 200)) $((now - 300)) >"$FAKE/state/alice.starts"
run_resume
check "hold off after 3 starts in the last 10 minutes" 0
if grep -q '^<3>.*holding off automatic resume' "$FAKE/log"; then echo "ok   holding off is logged at err"; else
  echo "FAIL no hold-off log" >&2
  fail=1
fi
setup "$ssh" 1 inactive
printf '%s\n' $((now - 100)) $((now - 700)) $((now - 800)) >"$FAKE/state/alice.starts"
run_resume
check "starts older than 10 minutes are not counted" 1
if [[ $(wc -l <"$FAKE/state/alice.starts") == 2 ]]; then echo "ok   old records are removed (2 left)"; else
  echo "FAIL start records: $(cat "$FAKE/state/alice.starts")" >&2
  fail=1
fi

# start and verify (failure on the first logout on 2026-12-15: GDM refused, and the unit's retries hit the start
# limit)
setup "$ssh" 1 failed
touch "$FAKE/limited"
run_resume
check "if it stays failed at the start limit, reset-failed first and then start" 1
if grep -q reset-failed "$FAKE/calls" && ! grep -q start-refused "$FAKE/calls" 2>/dev/null; then
  echo "ok   started after reset-failed"
else
  echo "FAIL reset-failed calls: $(cat "$FAKE/calls" 2>/dev/null)" >&2
  fail=1
fi
setup "$ssh" 1 inactive
echo 2 >"$FAKE/fail"
run_resume
check "if it fails right after starting, retry; the 3rd attempt succeeds" 3
if grep -q '^<5>.*started the headless session.*(attempt 3)' "$FAKE/log" && [[ $(wc -l <"$FAKE/state/alice.starts") == 1 ]]; then
  echo "ok   notice only when it started, and one start record"
else
  echo "FAIL log or record: $(cat "$FAKE/log")" >&2
  fail=1
fi
setup "$ssh" 1 inactive
echo 5 >"$FAKE/fail"
run_resume
rc=$?
check "after 3 failures, no more attempts" 3
if [[ $rc == 1 ]] && grep -q '^<3>.*could not start the headless session.*(tried 3 times; last state: failed)' "$FAKE/log" && ! grep -q '^<5>' "$FAKE/log"; then
  echo "ok   when it could not start: err (no notice), exit code 1"
else
  echo "FAIL exit code $rc, log: $(cat "$FAKE/log")" >&2
  fail=1
fi

# invalid user name
setup "$ssh" 1 inactive
LOGINCTL="$tmp/loginctl" SYSTEMCTL="$tmp/systemctl" STATE_DIR="$FAKE/state" SETTLE=0 \
  "$root/contrib/system/headless-resume.sh" '../x' 2>"$FAKE/log"
rc=$?
if [[ $rc == 2 ]] && [[ $(starts) == 0 ]]; then echo "ok   an invalid user name is rejected"; else
  echo "FAIL invalid user name: exit code $rc" >&2
  fail=1
fi

# The overrides are ignored without Y2_RESUME_TEST=1 and as root. (Only that line of the script is run: without the
# overrides the rest would look at the real system. Root is played by another variable in place of EUID)
guard=$(grep -m1 '^\[\[ .*Y2_RESUME_TEST' "$root/contrib/system/headless-resume.sh")
overrides_after() { # $1=EUID, $2=Y2_RESUME_TEST
  fake_uid=$1 Y2_RESUME_TEST=$2 SYSTEMCTL=fake STATE_DIR=fake bash -c "${guard//EUID/fake_uid}"'; echo "${SYSTEMCTL:-}${STATE_DIR:-}"'
}
if [[ $guard == *EUID* && $(overrides_after 1000 1) == fakefake && -z $(overrides_after 0 1) && -z $(overrides_after 1000 "") ]]; then
  echo "ok   the overrides are for tests only"
else
  echo "FAIL the overrides are used outside the tests" >&2
  fail=1
fi

# is-headless-session.sh: decides based on our own (id -u) sessions
me=$(id -u)
ish() {
  setup "$1" 1 inactive
  sed -i "s/ 1000 alice / $me $(id -un) /" "$FAKE/sessions"
  LOGINCTL="$tmp/loginctl" "$root/scripts/is-headless-session.sh" >/dev/null
}
expect_ish() { # $1=name, $2=sessions, $3=expected exit code
  ish "$2"
  local rc=$?
  if [[ $rc == "$3" ]]; then echo "ok   [is-headless] $1"; else
    echo "FAIL [is-headless] $1: exit code $rc (expected $3)" >&2
    fail=1
  fi
}
expect_ish "only a seatless wayland session: start" "5 1000 alice - wayland user active;$ssh" 0
expect_ish "a seat0 session: do not start" "$seat0;$ssh" 1
expect_ish "both seat0 and seatless: do not start" "$seat0;5 1000 alice - wayland user active" 1
expect_ish "SSH only: do not start" "$ssh;$mgr" 1
expect_ish "a closing headless session: do not start" "5 1000 alice - wayland user closing" 1

((fail == 0)) && echo "result: OK" || echo "result: FAILED" >&2
exit "$fail"
