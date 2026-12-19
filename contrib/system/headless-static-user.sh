#!/usr/bin/env bash
# フェーズ2b 案B（2026-12-15）：gnome-headless-session@<ユーザー>.service を、DynamicUser ではなく、ログインできない
# 専用のシステムユーザー y2-headless（主グループ gdm）で動かす。
#
# 理由：Ubuntu のシステムバス（dbus-daemon）は、DynamicUser の一時的な UID を名前に解決できず、認証の直後に接続を
# 切る（gdm-new-session の「Failed: The connection is closed」）。詳細は contrib/system/README.md。
#
# 変更するもの（どちらも --restore で戻す）
#   1. システムユーザー y2-headless（説明欄「y2-remote GDM headless session launcher」）：主グループ gdm、ほかのグループなし、ホームなし（/nonexistent）、
#      シェル /usr/sbin/nologin、パスワードはロック（useradd --system の既定）
#   2. ドロップイン /etc/systemd/system/gnome-headless-session@<ユーザー>.service.d/y2-remote-static-user.conf
#      DynamicUser=no、User=y2-headless、Group=gdm。ユニットのサンドボックスの設定は変えない（すべて残る）。
#      DynamicUser=yes が暗黙に付けていた ProtectSystem=strict・ProtectHome・PrivateTmp・RemoveIPC は明示して残す
#      （ProtectHome は暗黙の read-only より強い yes にする。gdm-new-session はホームを読まない）
# 変更しないもの：GDM の設定と polkit の規則、dbus の設定、ユニットの本体、ほかのユーザーのインスタンス。開始もしない
#
# 使い方: sudo ./contrib/system/headless-static-user.sh [--restore] [ユーザー]   （ユーザーの既定は SUDO_USER）
set -euo pipefail

restore=0
if [[ ${1:-} == --restore ]]; then
  restore=1
  shift
fi
user=${1:-${SUDO_USER:-}}
if [[ $(id -u) != 0 ]]; then
  echo "sudo で実行してください" >&2
  exit 1
fi
if [[ -z $user || ! $user =~ ^[a-z_][a-z0-9_-]*$ ]] || ! getent passwd "$user" >/dev/null; then
  echo "ユーザーが不正です: '$user'" >&2
  exit 2
fi

svc_user=y2-headless
svc_home=/nonexistent
svc_shell=/usr/sbin/nologin
# 説明欄（GECOS）。/etc/passwd の区切り文字のコロンは使えない（useradd が「invalid comment」で拒否する。2026-12-15）
svc_comment="y2-remote GDM headless session launcher"
# passwd・group に書く値に、区切り文字（コロン、改行）や制御文字が含まれないことを確かめる
for v in "$svc_user" "$svc_home" "$svc_shell" "$svc_comment" gdm; do
  if [[ $v == *[:[:cntrl:]]* ]]; then
    echo "✘ passwd・group に書けない文字（コロン・改行など）を含む値があります: '$v'" >&2
    exit 1
  fi
done
unit="gnome-headless-session@$user.service"
dropin_dir="/etc/systemd/system/$unit.d"
dropin="$dropin_dir/y2-remote-static-user.conf"

if ((restore)); then
  echo "=== 元に戻す"
  changed=0
  if [[ -f $dropin ]]; then
    rm -f "$dropin"
    rmdir --ignore-fail-on-non-empty "$dropin_dir"
    echo "消しました：$dropin"
    changed=1
  else
    echo "変更なし：$dropin はありません"
  fi
  ((changed)) && systemctl daemon-reload
  if getent passwd "$svc_user" >/dev/null; then
    # 使っているインスタンスが残っていないこと（ほかのユーザーのインスタンスも含む）
    others=$(grep -ls "^User=$svc_user$" /etc/systemd/system/gnome-headless-session@*.service.d/y2-remote-static-user.conf 2>/dev/null || true)
    if [[ -n $others ]]; then
      echo "注意：$svc_user はほかのインスタンスで使われているため、残しました：$others" >&2
    elif pgrep -u "$svc_user" >/dev/null; then
      echo "注意：$svc_user のプロセスが動いているため、消しませんでした（止めてからもう一度実行してください）" >&2
      exit 1
    else
      userdel "$svc_user"
      echo "消しました：ユーザー $svc_user"
    fi
  else
    echo "変更なし：ユーザー $svc_user はありません"
  fi
  systemctl reset-failed "$unit" 2>/dev/null || true
  echo "ユニットは DynamicUser の元の設定に戻りました（このマシンでは開始できない状態）"
  exit 0
fi

echo "=== 1. 前提の確認"
if ! getent group gdm >/dev/null; then
  echo "✘ gdm グループがありません" >&2
  exit 1
fi
gdm_gid=$(getent group gdm | cut -d: -f3)
if ! grep -q 'gnome-headless-session@' /usr/share/polkit-1/rules.d/20-gdm.rules 2>/dev/null ||
  ! grep -q 'isInGroup("gdm")' /usr/share/polkit-1/rules.d/20-gdm.rules; then
  echo "✘ GDM の polkit の規則が想定と違います（gdm グループと、ユニット名での許可）" >&2
  exit 1
fi
echo "✔ gdm グループ（$gdm_gid）と、GDM の polkit の規則（gdm グループ ＋ ユニット名 gnome-headless-session@<ユーザー>.service）"

echo "=== 2. システムユーザー $svc_user"
if ent=$(getent passwd "$svc_user"); then
  IFS=: read -r _ _ uid gid _ home shell <<<"$ent"
  if [[ $gid != "$gdm_gid" || $shell != "$svc_shell" || $home != "$svc_home" ]] || ((uid >= 1000)); then
    echo "✘ $svc_user が既にあり、想定と違います（$ent）。手で確かめてください" >&2
    exit 1
  fi
  echo "変更なし：$ent"
else
  useradd --system --gid gdm --no-create-home --home-dir "$svc_home" --shell "$svc_shell" \
    --comment "$svc_comment" "$svc_user"
  echo "作りました：$(getent passwd "$svc_user")"
fi
# 主グループ gdm だけ（補助のグループなし）、パスワードはロック
groups_of=$(id -nG "$svc_user")
if [[ $groups_of != gdm ]]; then
  echo "✘ $svc_user のグループが gdm だけではありません：$groups_of" >&2
  exit 1
fi
pw=$(getent shadow "$svc_user" | cut -d: -f2)
if [[ $pw != '!'* && $pw != '*'* ]]; then
  echo "✘ $svc_user のパスワードがロックされていません" >&2
  exit 1
fi
echo "✔ グループは gdm だけ、パスワードはロック（${pw:0:1}）、ログインのシェルなし"

echo "=== 3. ドロップイン"
want=$(
  cat <<EOF
# y2-remote（フェーズ2b 案B、2026-12-15）：contrib/system/headless-static-user.sh が置く。--restore で消す。
# Ubuntu の dbus-daemon は DynamicUser の一時的な UID を解決できず、システムバスへの接続を切るため、
# ログインできない専用のシステムユーザーで動かす。ユニットのサンドボックスの設定は本体のまま。
[Service]
DynamicUser=no
User=$svc_user
Group=gdm
# DynamicUser=yes が暗黙に付けていたもの（ProtectHome は暗黙の read-only より強くする）
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
RemoveIPC=yes
EOF
)
if [[ -f $dropin ]] && [[ $(cat "$dropin") == "$want" ]]; then
  echo "変更なし：$dropin"
else
  install -d -m 0755 "$dropin_dir"
  printf '%s\n' "$want" >"$dropin.tmp"
  chmod 0644 "$dropin.tmp"
  mv "$dropin.tmp" "$dropin"
  echo "置きました：$dropin"
  systemctl daemon-reload
fi

echo "=== 4. 確認（開始はしない）"
systemctl show "$unit" -p DynamicUser -p User -p Group -p ProtectSystem -p ProtectHome -p PrivateTmp -p RemoveIPC \
  -p PrivateNetwork -p RestrictAddressFamilies -p SystemCallFilter -p NoNewPrivileges -p CapabilityBoundingSet |
  cut -c1-120
systemctl reset-failed "$unit" 2>/dev/null || true
echo
echo "開始するには（ローカルのセッションがないとき）：sudo systemctl start $unit"
echo "（または sudo ./contrib/system/setup-headless-session.sh --auto-resume $user）"
