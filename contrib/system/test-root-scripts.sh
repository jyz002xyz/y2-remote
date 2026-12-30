#!/usr/bin/env bash
# Tests the scripts that run as root (contrib/system/lid-ignore.sh, contrib/system/disable-system-rdp.sh, and how
# contrib/system/setup-headless-session.sh installs files) without root (added 2026-12-15).
#
# They run as "root" inside a user namespace (unshare -rm; not sudo; privileges stay those of this user), with
# systemctl, busctl, grdctl and so on replaced by fake commands. A temporary directory is mounted over
# /etc/systemd/logind.conf.d only inside this namespace (the real /etc and system settings are not touched; it
# disappears at the end).
# What is checked: idempotence (the second run changes nothing and does not reload), --restore, failure when the
# logind PID changes, credential removal (also succeeds when they are already gone), --show-credentials not being
# used, and the message that --restore does not bring the credentials back.
#
# Usage: ./contrib/system/test-root-scripts.sh
# Fails where user namespaces cannot be created (CI containers etc.). Only with Y2_SKIP_IF_NO_USERNS=1 is it skipped,
# with the reason printed.
# In A && B || C, C does not run after ok (it only echoes and does not fail). $ in the fake commands is kept literally
# shellcheck disable=SC2015,SC2016
set -u
if [[ ${Y2_ROOTTEST_NS:-} != 1 ]]; then
  if [[ ${Y2_SKIP_IF_NO_USERNS:-} == 1 ]] && ! unshare -rm true 2>/dev/null; then
    echo "SKIP script/test-root-scripts: cannot create a user namespace (Y2_SKIP_IF_NO_USERNS=1)"
    exit 0
  fi
  exec env Y2_ROOTTEST_NS=1 unshare -rm "$0" "$@"
fi
R=$(cd "$(dirname "$0")" && pwd)
H=$(mktemp -d)
trap 'umount /etc/systemd/logind.conf.d 2>/dev/null; rm -rf "$H"' EXIT
mkdir -p "$H/bin" "$H/confd" "$H/state"
export ST=$H/state PATH=$H/bin:$PATH

# ---- fake commands ----
cat >"$H/bin/busctl" <<'FAKE'
#!/bin/bash
# fake busctl: get-property ... <name>. Reads from $ST/props
k=${@: -1}
case $k in LidClosed|OnExternalPower) echo "b true";; *) v=$(grep "^$k=" "$ST/props" | cut -d= -f2-); echo "s \"$v\"";; esac
FAKE
cat >"$H/bin/systemctl" <<'FAKE'
#!/bin/bash
# fake systemctl
echo "systemctl $*" >>"$ST/calls"
case "$*" in
  "show -p MainPID --value systemd-logind.service") echo 1652;;
  "reload systemd-logind.service")
    # reload: apply the drop-ins in name order
    printf 'HandleLidSwitch=suspend\nHandleLidSwitchExternalPower=\nHandleLidSwitchDocked=ignore\n' >"$ST/props"
    for f in /etc/systemd/logind.conf.d/*.conf; do [ -f "$f" ] || continue
      grep -E '^HandleLid' "$f" | while IFS== read -r k v; do sed -i "s/^$k=.*/$k=$v/" "$ST/props"; done; done;;
  "is-enabled --quiet gnome-remote-desktop.service") [ "$(cat $ST/enabled)" = 1 ];;
  "is-active --quiet gnome-remote-desktop.service") [ "$(cat $ST/active)" = 1 ];;
  "disable --now gnome-remote-desktop.service") echo 0 >$ST/enabled; echo 0 >$ST/active; echo 0 >$ST/listen;;
  "enable --now gnome-remote-desktop.service") echo 1 >$ST/enabled; echo 1 >$ST/active;;
  "daemon-reload") ;;
  *) echo "fake systemctl: unexpected $*" >&2; exit 9;;
esac
FAKE
cat >"$H/bin/loginctl" <<'FAKE'
#!/bin/bash
printf '1 a\n2 b\n3 c\n'
FAKE
cat >"$H/bin/systemd-inhibit" <<'FAKE'
#!/bin/bash
exit 0
FAKE
cat >"$H/bin/sleep" <<'FAKE'
#!/bin/bash
exit 0
FAKE
cat >"$H/bin/ss" <<'FAKE'
#!/bin/bash
[ "$(cat $ST/listen)" = 1 ] && echo "LISTEN 0 5 *:3389 *:*"; exit 0
FAKE
cat >"$H/bin/grdctl" <<'FAKE'
#!/bin/bash
echo "grdctl $*" >>"$ST/calls"
echo "Init TPM credentials failed because No TPM device found, using GKeyFile as fallback." >&2
case "$*" in
  "--system status") u=$([ "$(cat $ST/cred)" = 1 ] && echo "(hidden)" || echo "(empty)")
    printf 'Overall:\n\tUnit status: x\nRDP:\n\tStatus: %s\n\tPort: 3389\n\tUsername: %s\n\tPassword: %s\n' "$(cat $ST/rdp)" "$u" "$u";;
  "--system rdp disable") echo disabled >$ST/rdp; echo 0 >$ST/enabled; echo 0 >$ST/active; echo 0 >$ST/listen;;
  "--system rdp enable") echo enabled >$ST/rdp; echo 1 >$ST/listen;;
  "--system rdp clear-credentials") if [ "$(cat $ST/cred)" = 0 ]; then echo "Username not set" >&2; exit 1; fi; echo 0 >$ST/cred;;
  *) echo "fake grdctl: unexpected $*" >&2; exit 9;;
esac
FAKE
chmod +x "$H/bin"/*

mount --bind "$H/confd" /etc/systemd/logind.conf.d || { echo "bind mount inside the namespace failed"; exit 1; }
cat >/etc/systemd/logind.conf.d/60-example.conf <<'CONF'
[Login]
HandleLidSwitch=suspend
HandleLidSwitchExternalPower=lock
HandleLidSwitchDocked=lock
CONF
printf 'HandleLidSwitch=suspend\nHandleLidSwitchExternalPower=lock\nHandleLidSwitchDocked=lock\n' >"$ST/props"
fail=0; ok() { echo "  ok   $1"; }; ng() { echo "  FAIL $1"; fail=1; }
reloads() { grep -c "reload systemd-logind" "$ST/calls" 2>/dev/null || true; }
f=/etc/systemd/logind.conf.d/70-y2-remote-lid-ignore.conf
echo "== lid-ignore: first run"; "$R/lid-ignore.sh" >"$H/o1" 2>&1; e=$?; sed 's/^/    /' "$H/o1"
[ $e = 0 ] && [ -f $f ] && [ "$(reloads)" = 1 ] && grep -q "HandleLidSwitchDocked=ignore" "$ST/props" && ok "installed, reloaded once, value is ignore" || ng "first run (exit=$e reload=$(reloads))"
[ "$(stat -c %a $f)" = 644 ] && ok "mode 0644" || ng "mode $(stat -c %a $f)"
echo "== lid-ignore: second run (idempotent)"; "$R/lid-ignore.sh" >"$H/o2" 2>&1; e=$?; sed 's/^/    /' "$H/o2"
[ $e = 0 ] && [ "$(reloads)" = 1 ] && grep -q "no change: .*same content" "$H/o2" && ok "no change, no reload" || ng "second run (exit=$e reload=$(reloads))"
echo "== lid-ignore: the file exists but logind has not re-read it"; printf 'HandleLidSwitch=suspend\nHandleLidSwitchExternalPower=lock\nHandleLidSwitchDocked=lock\n' >"$ST/props"
"$R/lid-ignore.sh" >"$H/o3" 2>&1; e=$?; [ $e = 0 ] && [ "$(reloads)" = 2 ] && ok "decided by the values and reloaded" || ng "with old values (exit=$e reload=$(reloads))"
echo "== lid-ignore: --restore"; "$R/lid-ignore.sh" --restore >"$H/o4" 2>&1; e=$?; sed 's/^/    /' "$H/o4"
[ $e = 0 ] && [ ! -f $f ] && [ "$(reloads)" = 3 ] && grep -q "HandleLidSwitchExternalPower=lock" "$ST/props" && [ -f /etc/systemd/logind.conf.d/60-example.conf ] && ok "removed and reloaded, back to the value in 60-example.conf (lock), and 60 is kept" || ng "--restore (exit=$e reload=$(reloads))"
echo "== lid-ignore: --restore second run"; "$R/lid-ignore.sh" --restore >"$H/o5" 2>&1; e=$?
[ $e = 0 ] && [ "$(reloads)" = 3 ] && grep -q "no change" "$H/o5" && ok "no change, no reload" || ng "--restore second run (exit=$e reload=$(reloads))"
echo "== lid-ignore: fail if the logind PID changes on reload"
sed -i 's/echo 1652;;/n=$(cat $ST\/pidn 2>\/dev\/null || echo 0); echo $((1652+n)); echo $((n+1)) >$ST\/pidn;;/' "$H/bin/systemctl"
"$R/lid-ignore.sh" >"$H/o6" 2>&1; e=$?; [ $e != 0 ] && grep -q "PID changed" "$H/o6" && ok "ended with failure (exit=$e)" || ng "PID change not detected (exit=$e)"
sed -i 's/n=$(cat $ST\/pidn 2>\/dev\/null || echo 0); echo $((1652+n)); echo $((n+1)) >$ST\/pidn;;/echo 1652;;/' "$H/bin/systemctl"

echo "== disable-system-rdp: --clear-credentials (RDP running, credentials present)"
echo 1 >"$ST"/enabled; echo 1 >"$ST"/active; echo 1 >"$ST"/listen; echo 1 >"$ST"/cred; echo enabled >"$ST"/rdp
"$R/disable-system-rdp.sh" --clear-credentials >"$H/r1" 2>&1; e=$?; sed 's/^/    /' "$H/r1"
[ $e = 0 ] && [ "$(cat "$ST"/cred)" = 0 ] && [ "$(cat "$ST"/listen)" = 0 ] && grep -q "no RDP credentials are stored" "$H/r1" && ok "disabled and removed the credentials" || ng "--clear-credentials (exit=$e)"
grep -q -- "--show-credentials" "$ST/calls" && ng "--show-credentials was used" || ok "--show-credentials is not used"
[ "$(grep -c '^systemctl daemon-reload$' "$ST/calls")" = 1 ] && grep -q "daemon-reload" "$H/r1" && ok "daemon-reload done once at the end" || ng "no daemon-reload"
echo "== disable-system-rdp: --clear-credentials second run (no credentials; grdctl returns failure)"
"$R/disable-system-rdp.sh" --clear-credentials >"$H/r2" 2>&1; e=$?; sed 's/^/    /' "$H/r2"
[ $e = 0 ] && grep -q "no RDP credentials are stored" "$H/r2" && ok "ended with success" || ng "second run (exit=$e)"
echo "== disable-system-rdp: --restore (no credentials)"
"$R/disable-system-rdp.sh" --restore >"$H/r3" 2>&1; e=$?; sed 's/^/    /' "$H/r3"
[ $e = 0 ] && [ "$(cat "$ST"/enabled)" = 1 ] && grep -q "do not come back" "$H/r3" && grep -q "set-credentials <user>" "$H/r3" && ok "re-enabled, and showed that the credentials do not come back and how to set them again" || ng "--restore (exit=$e)"
echo "== disable-system-rdp: no arguments (as before; credentials are not touched)"
echo 1 >"$ST"/cred; "$R/disable-system-rdp.sh" >"$H/r4" 2>&1; e=$?
[ $e = 0 ] && [ "$(cat "$ST/cred")" = 1 ] && ! grep -q "clear-credentials" "$H/r4" && ok "disabled only (credentials kept)" || ng "no arguments (exit=$e)"
echo "== disable-system-rdp: invalid argument"; "$R/disable-system-rdp.sh" --bogus >/dev/null 2>&1; e=$?; [ $e = 2 ] && ok "prints usage and exits 2" || ng "exit=$e"
echo "== setup-headless-session: place (installs only below directories that only root can change)"
# Only its functions are taken from the script. In this namespace the directories above $H do not belong to "root", so
# stat reports them as root's, except those below $H/w
cat >"$H/place.sh" <<'SH'
set -euo pipefail
eval "$(sed -n -e '/^root_only() {/,/^}/p' -e '/^check_dirs() {/,/^}/p' -e '/^place() {/,/^}/p' "$1/setup-headless-session.sh")"
stat() { case ${@: -1} in "$H"/w/*) command stat "$@" ;; *) echo "0 755" ;; esac; }
place "$H/src" "$2" 0755
SH
export H; echo content >"$H/src"; umask 022; mkdir -p "$H/w/good" "$H/w/open/sub" "$H/w/other"; chmod 0775 "$H/w/open"
place() { bash "$H/place.sh" "$R" "$H/w/$1" >"$H/p" 2>&1; }
place good/new/x && cmp -s "$H/src" "$H/w/good/new/x" && [ "$(stat -c %a "$H/w/good/new/x")" = 755 ] && ok "installed" || ng "not installed: $(cat "$H/p")"
place good/new/x; [ $? = 1 ] && grep -q "no change" "$H/p" && ok "the same content is not installed again" || ng "second time: $(cat "$H/p")"
chmod 0777 "$H/w/good/new/x"; place good/new/x && [ "$(stat -c %a "$H/w/good/new/x")" = 755 ] && ok "a file others can change is replaced" || ng "loose file: $(cat "$H/p")"
! place open/sub/x && [ ! -e "$H/w/open/sub/x" ] && grep -q "FAIL .*/open must" "$H/p" && ok "refused below a directory its group can change" || ng "open directory: $(cat "$H/p")"
ln -s ../open/sub "$H/w/other/link"; ! place other/link/x && [ ! -e "$H/w/open/sub/x" ] && ok "refused through a symbolic link to it" || ng "symbolic link: $(cat "$H/p")"
echo "== setup-headless-session: place stops when a file cannot be installed"
echo old >"$H/w/good/new/x"
cat >"$H/place-fail.sh" <<'SH'
install() { return 1; }
source "$H/place-body.sh"
place "$H/src" "$2" 0755 || true
echo "went on"
SH
sed '$d' "$H/place.sh" >"$H/place-body.sh"
bash "$H/place-fail.sh" "$R" "$H/w/good/new/x" >"$H/p" 2>&1; e=$?
[ $e = 1 ] && grep -q "FAIL cannot install" "$H/p" && ! grep -q "went on\|installed:" "$H/p" && ok "stopped" || ng "exit=$e: $(cat "$H/p")"
[ $fail = 0 ] && echo "result: OK" || { echo "result: FAILED"; exit 1; }
