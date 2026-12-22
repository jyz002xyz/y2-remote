#!/bin/sh
# Installs, updates and removes the package for the current user and checks the result. For disposable machines only (the
# CI runner): it installs into the home directory and loads LaunchAgents.
#
#   packaging/macos/test-pkg.sh --disposable FIRST.pkg SECOND.pkg
set -eu

[ "$#" = 3 ] && [ "$1" = --disposable ] || {
	echo "usage: test-pkg.sh --disposable FIRST.pkg SECOND.pkg (changes this account: only on a machine that can be thrown away)" >&2
	exit 2
}
first=$2
second=$3
prog="$HOME/Applications/y2-remote"
app="$HOME/Applications/Y2RemoteHelper.app"
agents="$HOME/Library/LaunchAgents"
data="$HOME/Library/Application Support/y2-remote"
gw=io.github.y2remote.gateway
for p in "$prog" "$app" "$data" "$agents/$gw.plist"; do
	[ ! -e "$p" ] || { echo "$p exists: y2-remote is already in this account" >&2; exit 1; }
done

failed=0
ok() { echo "ok    $1"; }
ng() {
	echo "FAIL  $1"
	failed=$((failed + 1))
}
check() {
	what=$1
	shift
	if "$@" >/dev/null 2>&1; then ok "$what"; else ng "$what"; fi
}
refuse() {
	what=$1
	shift
	if "$@" >/dev/null 2>&1; then ng "$what"; else ok "$what"; fi
}
gateway_pid() { launchctl print "gui/$(id -u)/$gw" 2>/dev/null | awk '$1 == "pid" {print $3; exit}'; }
answers() {
	i=0
	while [ "$i" -lt 40 ]; do
		if curl -fsS --max-time 5 -o /dev/null http://localhost:8443/enroll 2>/dev/null; then return 0; fi
		i=$((i + 1))
		sleep 0.5
	done
	return 1
}

installer -pkg "$first" -target CurrentUserHomeDirectory
for f in "$prog/gateway" "$prog/y2-remotectl" "$app"; do
	n=$(basename "$f")
	check "$n: the signature is valid" codesign --verify --strict "$f"
	if codesign --display --verbose=2 "$f" 2>&1 | grep -q 'flags=.*runtime'; then ok "$n: hardened runtime"; else ng "$n: hardened runtime"; fi
	if codesign --display --entitlements - --xml "$f" 2>/dev/null | grep -q '<key>'; then ng "$n: no entitlements"; else ok "$n: no entitlements"; fi
done
check "both architectures" lipo "$prog/gateway" -verify_arch arm64 x86_64
refuse "no test files" test -e "$prog/web/test"
refuse "a first installation starts nothing" test -e "$agents/$gw.plist"

"$prog/y2-remote-agents" start
check "the gateway answers with its page" answers
"$prog/y2-remote-agents" status
mode=$(stat -f %Lp "$HOME/Library/Logs/y2-remote")
if [ "$mode" = 700 ]; then ok "the log directory is private"; else ng "the log directory is private ($mode)"; fi
old=$(gateway_pid)

installer -pkg "$second" -target CurrentUserHomeDirectory
check "updated: the gateway answers" answers
new=$(gateway_pid)
if [ -n "$old" ] && [ -n "$new" ] && [ "$old" != "$new" ]; then ok "updated: the gateway was started again"; else ng "updated: the gateway was started again ($old, $new)"; fi

"$prog/y2-remote-agents" uninstall
for p in "$prog" "$app" "$agents/$gw.plist" "$agents/io.github.y2remote.helper.plist"; do refuse "removed: $(basename "$p")" test -e "$p"; done
refuse "removed: the gateway does not run" launchctl print "gui/$(id -u)/$gw"
check "removed: the settings are kept" test -d "$data"

if [ "$failed" != 0 ]; then
	echo "$failed checks failed; the gateway's log:" >&2
	tail -n 30 "$HOME/Library/Logs/y2-remote/gateway.log" >&2 || true
	exit 1
fi
echo "result: OK"
