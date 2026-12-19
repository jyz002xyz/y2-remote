#!/usr/bin/env bash
# root で実行するスクリプト（contrib/system/lid-ignore.sh、contrib/system/disable-system-rdp.sh）を、root なしで試す（2026-12-15 追加）。
#
# ユーザー名前空間（unshare -rm。sudo ではない。権限はこのユーザーのまま）の中の「root」で動かし、
# systemctl・busctl・grdctl などは偽のコマンドに差し替える。/etc/systemd/logind.conf.d はこの名前空間の中だけで
# 一時のディレクトリをかぶせる（本物の /etc とシステムの設定には触れない。終わると消える）。
# 確かめること：冪等（2 回目は何も変えず reload もしない）、--restore、logind の PID が変わったら失敗、
# 資格情報を消す（すでにないときも成功）、--show-credentials を使わない、--restore で資格情報が戻らないことの表示。
#
# 使い方: ./contrib/system/test-root-scripts.sh
# ユーザー名前空間を作れない環境（CI のコンテナなど）では失敗する。Y2_SKIP_IF_NO_USERNS=1 のときだけ、理由を出して飛ばす。
# A && B || C の C は、ok（echo だけで失敗しない）の後には動かない。偽のコマンドの中の $ は書いたとおりに残す
# shellcheck disable=SC2015,SC2016
set -u
if [[ ${Y2_ROOTTEST_NS:-} != 1 ]]; then
  if [[ ${Y2_SKIP_IF_NO_USERNS:-} == 1 ]] && ! unshare -rm true 2>/dev/null; then
    echo "ユーザー名前空間を作れないので、この試験を飛ばします（Y2_SKIP_IF_NO_USERNS=1）"
    exit 0
  fi
  exec env Y2_ROOTTEST_NS=1 unshare -rm "$0" "$@"
fi
R=$(cd "$(dirname "$0")" && pwd)
H=$(mktemp -d)
trap 'umount /etc/systemd/logind.conf.d 2>/dev/null; rm -rf "$H"' EXIT
mkdir -p "$H/bin" "$H/confd" "$H/state"
export ST=$H/state PATH=$H/bin:$PATH

# ---- 偽のコマンド ----
cat >"$H/bin/busctl" <<'FAKE'
#!/bin/bash
# 偽の busctl：get-property ... <名前>。$ST/props から読む
k=${@: -1}
case $k in LidClosed|OnExternalPower) echo "b true";; *) v=$(grep "^$k=" "$ST/props" | cut -d= -f2-); echo "s \"$v\"";; esac
FAKE
cat >"$H/bin/systemctl" <<'FAKE'
#!/bin/bash
# 偽の systemctl
echo "systemctl $*" >>"$ST/calls"
case "$*" in
  "show -p MainPID --value systemd-logind.service") echo 1652;;
  "reload systemd-logind.service")
    # 読み直し：ドロップインを名前の順に重ねる
    printf 'HandleLidSwitch=suspend\nHandleLidSwitchExternalPower=\nHandleLidSwitchDocked=ignore\n' >"$ST/props"
    for f in /etc/systemd/logind.conf.d/*.conf; do [ -f "$f" ] || continue
      grep -E '^HandleLid' "$f" | while IFS== read -r k v; do sed -i "s/^$k=.*/$k=$v/" "$ST/props"; done; done;;
  "is-enabled --quiet gnome-remote-desktop.service") [ "$(cat $ST/enabled)" = 1 ];;
  "is-active --quiet gnome-remote-desktop.service") [ "$(cat $ST/active)" = 1 ];;
  "disable --now gnome-remote-desktop.service") echo 0 >$ST/enabled; echo 0 >$ST/active; echo 0 >$ST/listen;;
  "enable --now gnome-remote-desktop.service") echo 1 >$ST/enabled; echo 1 >$ST/active;;
  "daemon-reload") ;;
  *) echo "偽の systemctl：想定外 $*" >&2; exit 9;;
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
  *) echo "偽の grdctl：想定外 $*" >&2; exit 9;;
esac
FAKE
chmod +x "$H/bin"/*

mount --bind "$H/confd" /etc/systemd/logind.conf.d || { echo "名前空間の中での bind に失敗"; exit 1; }
cat >/etc/systemd/logind.conf.d/60-example.conf <<'CONF'
[Login]
HandleLidSwitch=suspend
HandleLidSwitchExternalPower=lock
HandleLidSwitchDocked=lock
CONF
printf 'HandleLidSwitch=suspend\nHandleLidSwitchExternalPower=lock\nHandleLidSwitchDocked=lock\n' >"$ST/props"
fail=0; ok() { echo "  ✔ $1"; }; ng() { echo "  ✘ $1"; fail=1; }
reloads() { grep -c "reload systemd-logind" "$ST/calls" 2>/dev/null || true; }
f=/etc/systemd/logind.conf.d/70-y2-remote-lid-ignore.conf
echo "== lid-ignore：1 回目"; "$R/lid-ignore.sh" >"$H/o1" 2>&1; e=$?; sed 's/^/    /' "$H/o1"
[ $e = 0 ] && [ -f $f ] && [ "$(reloads)" = 1 ] && grep -q "HandleLidSwitchDocked=ignore" "$ST/props" && ok "置いて reload 1 回、値は ignore" || ng "1 回目（exit=$e reload=$(reloads)）"
[ "$(stat -c %a $f)" = 644 ] && ok "権限 0644" || ng "権限 $(stat -c %a $f)"
echo "== lid-ignore：2 回目（冪等）"; "$R/lid-ignore.sh" >"$H/o2" 2>&1; e=$?; sed 's/^/    /' "$H/o2"
[ $e = 0 ] && [ "$(reloads)" = 1 ] && grep -q "変更なし：.*同じ内容" "$H/o2" && ok "変更なし・reload しない" || ng "2 回目（exit=$e reload=$(reloads)）"
echo "== lid-ignore：ファイルはあるが logind が読み直していない"; printf 'HandleLidSwitch=suspend\nHandleLidSwitchExternalPower=lock\nHandleLidSwitchDocked=lock\n' >"$ST/props"
"$R/lid-ignore.sh" >"$H/o3" 2>&1; e=$?; [ $e = 0 ] && [ "$(reloads)" = 2 ] && ok "値で判断して reload した" || ng "古い値のとき（exit=$e reload=$(reloads)）"
echo "== lid-ignore：--restore"; "$R/lid-ignore.sh" --restore >"$H/o4" 2>&1; e=$?; sed 's/^/    /' "$H/o4"
[ $e = 0 ] && [ ! -f $f ] && [ "$(reloads)" = 3 ] && grep -q "HandleLidSwitchExternalPower=lock" "$ST/props" && [ -f /etc/systemd/logind.conf.d/60-example.conf ] && ok "消して reload、60-example.conf の値（lock）に戻り、60 は残る" || ng "--restore（exit=$e reload=$(reloads)）"
echo "== lid-ignore：--restore 2 回目"; "$R/lid-ignore.sh" --restore >"$H/o5" 2>&1; e=$?
[ $e = 0 ] && [ "$(reloads)" = 3 ] && grep -q "変更なし" "$H/o5" && ok "変更なし・reload しない" || ng "--restore 2 回目（exit=$e reload=$(reloads)）"
echo "== lid-ignore：reload で logind の PID が変わったら失敗"
sed -i 's/echo 1652;;/n=$(cat $ST\/pidn 2>\/dev\/null || echo 0); echo $((1652+n)); echo $((n+1)) >$ST\/pidn;;/' "$H/bin/systemctl"
"$R/lid-ignore.sh" >"$H/o6" 2>&1; e=$?; [ $e != 0 ] && grep -q "PID が変わった" "$H/o6" && ok "失敗で終わった（exit=$e）" || ng "PID の変化を検出しない（exit=$e）"
sed -i 's/n=$(cat $ST\/pidn 2>\/dev\/null || echo 0); echo $((1652+n)); echo $((n+1)) >$ST\/pidn;;/echo 1652;;/' "$H/bin/systemctl"

echo "== disable-system-rdp：--clear-credentials（RDP は動いていて資格情報あり）"
echo 1 >"$ST"/enabled; echo 1 >"$ST"/active; echo 1 >"$ST"/listen; echo 1 >"$ST"/cred; echo enabled >"$ST"/rdp
"$R/disable-system-rdp.sh" --clear-credentials >"$H/r1" 2>&1; e=$?; sed 's/^/    /' "$H/r1"
[ $e = 0 ] && [ "$(cat "$ST"/cred)" = 0 ] && [ "$(cat "$ST"/listen)" = 0 ] && grep -q "保存されていない" "$H/r1" && ok "無効化して資格情報を消した" || ng "--clear-credentials（exit=$e）"
grep -q -- "--show-credentials" "$ST/calls" && ng "--show-credentials を使った" || ok "--show-credentials を使っていない"
[ "$(grep -c '^systemctl daemon-reload$' "$ST/calls")" = 1 ] && grep -q "daemon-reload" "$H/r1" && ok "最後に daemon-reload を 1 回行った" || ng "daemon-reload がない"
echo "== disable-system-rdp：--clear-credentials 2 回目（資格情報なし。grdctl は失敗を返す）"
"$R/disable-system-rdp.sh" --clear-credentials >"$H/r2" 2>&1; e=$?; sed 's/^/    /' "$H/r2"
[ $e = 0 ] && grep -q "保存されていない" "$H/r2" && ok "成功で終わった" || ng "2 回目（exit=$e）"
echo "== disable-system-rdp：--restore（資格情報なし）"
"$R/disable-system-rdp.sh" --restore >"$H/r3" 2>&1; e=$?; sed 's/^/    /' "$H/r3"
[ $e = 0 ] && [ "$(cat "$ST"/enabled)" = 1 ] && grep -q "戻らない" "$H/r3" && grep -q "set-credentials <ユーザー名>" "$H/r3" && ok "有効に戻し、資格情報は戻らないことと設定し直しの手順を表示" || ng "--restore（exit=$e）"
echo "== disable-system-rdp：引数なし（従来どおり。資格情報には触れない）"
echo 1 >"$ST"/cred; "$R/disable-system-rdp.sh" >"$H/r4" 2>&1; e=$?
[ $e = 0 ] && [ "$(cat "$ST/cred")" = 1 ] && ! grep -q "clear-credentials" "$H/r4" && ok "無効化だけ（資格情報は残る）" || ng "引数なし（exit=$e）"
echo "== disable-system-rdp：不正な引数"; "$R/disable-system-rdp.sh" --bogus >/dev/null 2>&1; e=$?; [ $e = 2 ] && ok "使い方を出して exit 2" || ng "exit=$e"
[ $fail = 0 ] && echo "結果：成功" || { echo "結果：失敗"; exit 1; }
