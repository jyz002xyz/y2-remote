#!/usr/bin/env bash
# Packaging tests (no root needed; nothing is installed).
#   1. The keys in the sample configuration files (packaging/*.conf) are valid gateway and helper flags (uncommented and loaded)
#   2. make deb builds a .deb whose contents (files, permissions, units, configuration files, scripts) are as designed
#   3. nfpm can build an rpm (its y2-capture is linked against this distribution's libraries; not for distribution)
# Without nfpm, 2 and 3 are skipped (go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2).
# Everything runs with temporary XDG directories; the resident gateway's and helper's paths are never used.
#
# Usage: ./scripts/test-packaging.sh
# shellcheck disable=SC2015 # ok always succeeds, so A && ok || ng is the same as if
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
y2_sandbox_env "$work"
y2_sandbox_guard "$work/norun"
envs=("${y2_sandbox_envs[@]}")
status=0
ok() { echo "  ok   $1"; }
ng() {
  echo "  FAIL $1" >&2
  status=1
}
result() {
  ((status == 0)) && echo "result: OK" || echo "result: FAILED"
}

echo "=== 1. Sample configuration files"
(cd gateway && CGO_ENABLED=0 go build -o "$work/gateway" ./cmd/gateway)
(cd helper-linux && CGO_ENABLED=0 go build -o "$work/helper-linux" ./cmd/helper-linux)
for name in gateway helper; do
  # Uncomment the comment lines of the form "#key = value" (the same key may appear more than once)
  sed -nE 's/^#([a-z][a-z-]* = .*)$/\1/p' "packaging/$name.conf" >"$work/$name.conf"
  chmod 0600 "$work/$name.conf"
  n=$(wc -l <"$work/$name.conf")
  bin=$work/gateway
  [[ $name == helper ]] && bin=$work/helper-linux
  # Stop at an unknown flag after reading the configuration file (if loading fails, "refusing to start" is printed)
  out=$(env "${envs[@]}" "$bin" -config "$work/$name.conf" -no-such-flag 2>&1 || true)
  if [[ $out == *"refusing to start"* ]]; then
    ng "sample $name.conf: $out"
  elif [[ $out == *"no-such-flag"* ]] && ((n > 0)); then
    ok "the $n lines of the sample $name.conf load as valid keys and values"
  else
    ng "cannot check the sample $name.conf: $out"
  fi
done

echo "=== The package version"
for v in 0.0.0-dev 1.2.3 1.2.3-rc.1 1.2.3~test+1; do
  command make -s check-version VERSION="$v" >/dev/null 2>&1 && ok "VERSION=$v" || ng "VERSION=$v is refused"
done
# shellcheck disable=SC2016 # the dollar signs are for make
for v in '' v1.2.3 '1.2 3' "1;touch $work/ran" "1\$(shell touch $work/ran)" "1\`touch $work/ran\`" "1'" '1"' 1/../2 '1$$x'; do
  command make -s check-version VERSION="$v" >/dev/null 2>&1 && ng "VERSION=$v is accepted" || ok "refused: VERSION=$v"
done
[[ ! -e $work/ran ]] && ok "no command in VERSION was run" || ng "a command in VERSION was run"

# The primary key and the two that sign, in this order, and nothing else: no other key, and no secret one
echo "=== The public key for apt"
if command -v gpg >/dev/null; then
  mkdir -m 700 "$work/gnupg"
  fprs=$(GNUPGHOME=$work/gnupg gpg --batch --with-colons --show-keys packaging/y2-remote.asc 2>/dev/null |
    awk -F: '$1 ~ /^(pub|sub|sec|ssb)$/ {t = $1} $1 == "fpr" {printf "%s %s ", t, $10}') || fprs="(gpg failed) ${fprs:-}"
  [[ $fprs == "pub 3B343F7E97DF020C75D1D6CD4F8AE23031085C5A sub 12EBB010097026752C4529B22516C3FAC22D4C62 sub 838A25D53BB46AF346032FB325EA78BC84132C8A " ]] &&
    ok "packaging/y2-remote.asc is the expected key" || ng "packaging/y2-remote.asc: $fprs"
else
  ng "gpg not found: the public key for apt cannot be checked"
fi

nfpm=$(command -v nfpm || true)
[[ -n $nfpm ]] || nfpm=$HOME/go/bin/nfpm
if [[ ! -x $nfpm ]]; then
  echo "SKIP script/test-packaging (the package): nfpm not found"
  result
  exit "$status"
fi
if ! pkg-config --exists libpipewire-0.3 gstreamer-app-1.0 2>/dev/null; then
  echo "SKIP script/test-packaging (the package): y2-capture cannot be built"
  result
  exit "$status"
fi

echo "=== 2. .deb"
command make -s deb VERSION=0.0.0~test NFPM="$nfpm" >"$work/make.log" 2>&1 || {
  cat "$work/make.log" >&2
  ng "make deb failed"
  exit 1
}
deb=$(ls dist/y2-remote_0.0.0~test*_amd64.deb)
ok "built: $deb ($(du -h "$deb" | cut -f1))"
dpkg-deb -c "$deb" >"$work/list"
dpkg-deb -I "$deb" >"$work/info"
mkdir "$work/x"
dpkg-deb -x "$deb" "$work/x"
dpkg-deb -e "$deb" "$work/ctl"

for f in ./usr/bin/y2-remote-gateway ./usr/bin/y2-remotectl ./usr/bin/y2-remote-settings ./usr/libexec/y2-remote/helper-linux \
  ./usr/libexec/y2-remote/y2-capture ./usr/libexec/y2-remote/is-headless-session; do
  grep -qE "^-rwxr-xr-x root/root .* $f$" "$work/list" && ok "$f (0755 root)" || ng "$f is missing or has the wrong permissions"
done
for f in ./usr/share/y2-remote/web/index.html ./usr/share/y2-remote/web/app.js ./usr/lib/systemd/user/y2-remote-gateway.service \
  ./usr/lib/systemd/user/y2-remote-helper.service ./etc/y2-remote/gateway.conf ./etc/y2-remote/helper.conf \
  ./usr/share/doc/y2-remote/LICENSE ./usr/share/doc/y2-remote/NOTICE ./usr/share/doc/y2-remote/THIRD_PARTY_LICENSES.md \
  ./usr/share/doc/y2-remote/CHANGELOG.md \
  ./usr/share/doc/y2-remote/docs/CONFIGURATION.md ./usr/share/y2-remote/contrib/system/setup-headless-session.sh \
  ./usr/share/y2-remote/contrib/system/README.md ./usr/share/y2-remote/contrib/system/systemd/y2-remote-headless-resume@.service \
  ./usr/share/y2-remote/settings/y2remote_settings/app.py ./usr/share/y2-remote/settings/y2remote_settings/protocol.py \
  ./usr/share/y2-remote/settings/y2remote_settings/model.py ./usr/share/y2-remote/settings/y2remote_settings/__init__.py \
  ./usr/share/y2-remote/settings/y2remote_settings/i18n.py ./usr/share/y2-remote/settings/y2remote_settings/pofile.py \
  ./usr/share/locale/ja/LC_MESSAGES/y2-remote-settings.mo \
  ./usr/share/applications/io.github.jyz002xyz.Y2RemoteSettings.desktop ./usr/share/doc/y2-remote/docs/SETTINGS.md \
  ./usr/share/doc/y2-remote/deploy/systemd-user/y2-remote-gateway-sandbox.conf; do
  grep -qE "^-rw-r--r-- root/root .* $f$" "$work/list" && ok "$f (0644 root)" || ng "$f is missing or has the wrong permissions"
done
# The public key for apt (checked above)
cmp -s packaging/y2-remote.asc "$work/x/usr/share/keyrings/y2-remote.asc" &&
  grep -qE '^-rw-r--r-- root/root .* \./usr/share/keyrings/y2-remote\.asc$' "$work/list" && ok "the public key for apt (0644 root)" || ng "the public key for apt in the .deb"
# Every relative link in the installed documents leads to an installed file, and the paths named in the samples exist
doc=$work/x/usr/share/doc/y2-remote
broken=$(find "$doc" -name '*.md' | while read -r f; do
  grep -oE '\]\([^) ]+\)' "$f" | sed -e 's/^](//' -e 's/)$//' -e 's/#.*//' | sort -u | while read -r l; do
    case $l in '' | *://* | mailto:*) continue ;; esac
    [[ -e $(dirname "$f")/$l ]] || echo "${f#"$doc"/} -> $l"
  done
done)
[[ -z $broken ]] && ok "the links between the installed documents work" || ng "broken links in the installed documents: $broken"
while read -r p; do
  [[ -f $work/x$p ]] && ok "$p, named in the sample configuration, is installed" || ng "$p, named in the sample configuration, is not installed"
done < <(grep -ohE '/usr/share/doc/y2-remote/[A-Za-z0-9./-]+\.md' packaging/*.conf | sort -u)
grep -q 'web/test' "$work/list" && ng "the web tests are in the package" || ok "the web tests are not in the package"
grep -q 'contrib/system/test-' "$work/list" && ng "the tests of the contrib scripts are in the package" || ok "the tests of the contrib scripts are not in the package"
[[ -n $(sh "$work/ctl/prerm" upgrade 1) ]] && ng "prerm says something on an update" || ok "prerm is silent on an update"
[[ $(sh "$work/ctl/prerm" remove) == *'disable --now'* ]] && ok "prerm tells how to stop the services" || ng "prerm does not tell how to stop the services"
# Scripts that change the system configuration are installed non-executable (the user picks one and runs it with bash)
grep -E 'contrib/system/.*\.sh$' "$work/list" | grep -q '^-rwx' && ng "the contrib scripts are executable" || ok "the contrib scripts are 0644 (run them explicitly with bash)"
# The configuration files are conffiles (not overwritten on upgrade)
for f in /etc/y2-remote/gateway.conf /etc/y2-remote/helper.conf; do
  grep -qx "$f" "$work/ctl/conffiles" && ok "$f is a conffile" || ng "$f is not in conffiles"
done
# Unit substitutions
for u in gateway helper shell; do
  f=$work/x/usr/lib/systemd/user/y2-remote-$u.service
  grep -v '^#' "$f" | grep -q '@' && ng "y2-remote-$u.service has an unsubstituted @...@" || ok "every @...@ in y2-remote-$u.service is substituted"
  grep -qE '^RestartPreventExitStatus=78( 3)?$' "$f" && grep -qx 'Environment=Y2_REMOTE_NO_RESTART_ON=78' "$f" && ok "y2-remote-$u.service: no restart on a configuration error (78), but after a crash (2)" || ng "y2-remote-$u.service: RestartPreventExitStatus"
done
grep -qx 'ExecStart=/usr/bin/y2-remote-gateway' "$work/x/usr/lib/systemd/user/y2-remote-gateway.service" && ok "the gateway's ExecStart" || ng "the gateway's ExecStart"
grep -qx 'ExecCondition=/usr/libexec/y2-remote/is-headless-session' "$work/x/usr/lib/systemd/user/y2-remote-helper.service" && ok "the helper's ExecCondition" || ng "the helper's ExecCondition"
grep -qx 'ExecStart=/usr/bin/y2-remote-gateway shell-service' "$work/x/usr/lib/systemd/user/y2-remote-shell.service" && ok "the ExecStart of the terminals" || ng "the ExecStart of the terminals"
# Terminals are off: the service refuses to run without shell = true (exit code 78, which systemd does not retry)
set +e
out=$(env "${envs[@]}" "$work/x/usr/bin/y2-remote-gateway" shell-service -config "$work/x/etc/y2-remote/gateway.conf" 2>&1)
c=$?
set -e
[[ $c == 78 && $out == *"terminals are off"* ]] && ok "terminals are off with the installed settings" || ng "shell-service with the installed settings: $c $out"
# The gateway's default web directory
"$work/x/usr/bin/y2-remote-gateway" -h 2>&1 | grep -q '(default "/usr/share/y2-remote/web")' && ok "the gateway's default web directory is /usr/share/y2-remote/web" || ng "the gateway's default web directory"
# Dependencies
grep -q 'Depends:.*libpipewire-0.3-0t64.*gstreamer1.0-pipewire' "$work/info" && ok "Depends has PipeWire and GStreamer" || ng "Depends: $(grep Depends "$work/info")"
grep -q 'Recommends:.*gstreamer1.0-plugins-ugly' "$work/info" && ok "Recommends has x264enc (plugins-ugly)" || ng "Recommends"
grep -q 'Depends:.*python3-gi.*gir1.2-gtk-4.0.*gir1.2-adw-1' "$work/info" && ok "Depends has the settings GUI's python3-gi, GTK4 and libadwaita" || ng "Depends lacks the GUI's dependencies"
grep -q 'settings-gui/tests\|tests/test_settings_gui' "$work/list" && ng "the GUI tests are in the package" || ok "the GUI tests are not in the package"
# The settings GUI uses the package installed in /usr/share/y2-remote/settings (--list does not use GTK; exit code 3
# without a gateway). The English message comes from the source; the Japanese one from the installed .mo
sed -e "s|/usr/share/y2-remote/settings|$work/x/usr/share/y2-remote/settings|" "$work/x/usr/bin/y2-remote-settings" >"$work/settings-launcher"
set +e
out=$(cd / && env -u LANGUAGE -u LC_ALL -u LC_MESSAGES LANG=C.UTF-8 PYTHONDONTWRITEBYTECODE=1 XDG_RUNTIME_DIR="$work/norun" \
  python3 "$work/settings-launcher" --list 2>&1)
c=$?
outja=$(cd / && env -u LC_ALL -u LC_MESSAGES LANGUAGE=ja LANG=ja_JP.UTF-8 Y2REMOTE_SETTINGS_LOCALEDIR="$work/x/usr/share/locale" \
  PYTHONDONTWRITEBYTECODE=1 XDG_RUNTIME_DIR="$work/norun" python3 "$work/settings-launcher" --list 2>&1)
cja=$?
set -e
[[ $c == 3 && $out == *"The gateway is not running"* ]] && ok "y2-remote-settings loads the installed package (exit code 3 without a gateway)" || ng "y2-remote-settings --list: $c $out"
# The expected text is the Japanese translation of "The gateway is not running" (settings-gui/po/ja.po)
[[ $cja == 3 && $outja == *"ゲートウェイが動いていません"* ]] && ok "y2-remote-settings prints Japanese with the installed .mo" || ng "y2-remote-settings --list in Japanese: $cja $outja"
grep -q '^Exec=y2-remote-settings$' "$work/x/usr/share/applications/io.github.jyz002xyz.Y2RemoteSettings.desktop" && ok "the .desktop Exec" || ng "the .desktop Exec"
if command -v desktop-file-validate >/dev/null; then
  desktop-file-validate "$work/x/usr/share/applications/io.github.jyz002xyz.Y2RemoteSettings.desktop" && ok "the .desktop passes desktop-file-validate" || ng "the .desktop validation"
fi
env "${envs[@]}" "$work/x/usr/bin/y2-remotectl" --help | grep -q 'config set' && ok "y2-remotectl runs" || ng "y2-remotectl"
# The post-install script changes no system configuration (headless sessions etc.) and enables no unit (it may print
# such commands). After an update, and only then, it says that the services need a restart
says() { sed -n '/^# On an update/,$p' "$work/ctl/postinst" | sh -s -- "$@" | grep -c 'try-restart' || true; }
[[ $(says configure 0.1.0) == 1 && $(says configure) == 0 && $(says 2) == 1 && $(says 1) == 0 ]] &&
  ok "postinst asks for a restart after an update only" || ng "postinst: the note about restarting"
grep -vE '^ *(#|echo )' "$work/ctl/postinst" | grep -qE 'systemctl|enable|logind|gdm|loginctl' && ng "postinst changes the system configuration" || ok "postinst only creates the group and the certificate directory"
# y2-capture's libraries
ldd "$work/x/usr/libexec/y2-remote/y2-capture" | grep -q 'not found' && ng "a library of y2-capture is not found" || ok "every library of y2-capture is found"
# The same .deb also runs on Debian 13 (glibc 2.41). y2-capture is the only program linked against the build system's
# libraries; one that needs a newer glibc would install there and then not start
glibc=$(LC_ALL=C grep -aoE 'GLIBC_[0-9]+(\.[0-9]+)+' "$work/x/usr/libexec/y2-remote/y2-capture" | sort -Vu | tail -1)
[[ -n $glibc && $(printf '%s\n' "$glibc" GLIBC_2.41 | sort -V | tail -1) == GLIBC_2.41 ]] &&
  ok "y2-capture needs no newer glibc than Debian 13 has (${glibc#GLIBC_})" || ng "y2-capture needs glibc ${glibc#GLIBC_}; Debian 13 has 2.41"

echo "=== The .deb for servers without a desktop"
if VERSION=0.0.0~test RELEASE=1 ARCH=amd64 "$nfpm" package -f packaging/nfpm-terminal.yaml -p deb -t "$work/terminal.deb" >"$work/terminal.log" 2>&1; then
  dpkg-deb -c "$work/terminal.deb" >"$work/tlist"
  dpkg-deb -I "$work/terminal.deb" >"$work/tinfo"
  ok "built ($(du -h "$work/terminal.deb" | cut -f1))"
  for f in ./usr/bin/y2-remote-gateway ./usr/bin/y2-remotectl ./usr/share/y2-remote/web/index.html ./etc/y2-remote/gateway.conf \
    ./usr/lib/systemd/user/y2-remote-gateway.service ./usr/lib/systemd/user/y2-remote-shell.service; do
    grep -qE " $f$" "$work/tlist" && ok "$f" || ng "$f is missing"
  done
  # (the documents are the same)
  parts=$(grep -v ' ./usr/share/doc/' "$work/tlist" | grep -E 'helper|y2-capture|settings|contrib' || true)
  [[ -z $parts ]] && ok "no parts for the screen" || ng "it has parts for the screen: $parts"
  grep -qE 'Depends:.*(gnome|gstreamer|pipewire|python)' "$work/tinfo" && ng "it depends on a desktop" || ok "it does not depend on a desktop"
  [[ $(grep -c 'Conflicts:' "$work/tinfo" "$work/info" | grep -c ':1$') == 2 ]] && ok "the two packages exclude each other" || ng "Conflicts"
  [[ $(sed -n 's/^ *Version: //p' "$work/tinfo") == 0.0.0~test* ]] && ok "the version" || ng "the version"
else
  ng "nfpm failed: $(tail -3 "$work/terminal.log")"
fi

echo "=== 3. .rpm (not for distribution; only checks that it can be built)"
if command make -s rpm VERSION=0.0.0~test NFPM="$nfpm" >"$work/rpm.log" 2>&1; then
  rpm=$(ls dist/y2-remote-0.0.0~test*.rpm)
  ok "built: $rpm ($(du -h "$rpm" | cut -f1))"
  rm -f "$rpm"
else
  ng "make rpm failed: $(tail -3 "$work/rpm.log")"
fi
rm -f "$deb"

result
exit "$status"
