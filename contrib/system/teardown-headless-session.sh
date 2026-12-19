#!/usr/bin/env bash
# フェーズ2b：contrib/system/setup-headless-session.sh で入れたものを元に戻す。
# **root で実行する**（sudo ./contrib/system/teardown-headless-session.sh [--keep-running] [ユーザー]）。何度実行してもよい（冪等）。
#
# 行うこと
#   1. 自動の再開の仕組みを撤去する：y2-remote-headless-resume@<ユーザー>.path を disable --now、確認用サービスを止める。
#      ほかのユーザーのインスタンスが有効でなければ、/etc/systemd/system/y2-remote-headless-resume@.{path,service} と
#      /usr/local/libexec/y2-remote/headless-resume、/run/y2-remote-headless-resume を消す
#   2. systemctl disable gnome-headless-session@<ユーザー>.service（次回の起動から始まらない）
#   3. --keep-running を付けなければ、ユニットを止める。**動作中のヘッドレスセッションは終了する**
#      （保存していない作業は失われる）
#   4. 旧方式（Restart=always）のドロップインがあれば消す。変更があれば systemctl daemon-reload
#
# GDM、gnome-remote-desktop、ufw、ユーザーの設定には触れない（setup も触れていない）。
set -euo pipefail

keep=0
user=""
for a in "$@"; do
  case $a in
    --keep-running) keep=1 ;;
    -h | --help)
      sed -n '2,15p' "$0"
      exit 0
      ;;
    -*)
      echo "未知のオプション: $a" >&2
      exit 2
      ;;
    *) user=$a ;;
  esac
done
user=${user:-${SUDO_USER:-}}

if ((EUID != 0)); then
  echo "root で実行してください（sudo $0 ${*:-}）" >&2
  exit 1
fi
if [[ -z $user || $user == root || ! $user =~ ^[a-z_][a-z0-9_-]*$ ]]; then
  echo "ユーザーを指定してください（例：sudo $0 alice）" >&2
  exit 2
fi
unit="gnome-headless-session@$user.service"
resume_path="y2-remote-headless-resume@$user.path"
resume_svc="y2-remote-headless-resume@$user.service"
legacy_dropin="/etc/systemd/system/$unit.d/y2-remote.conf"
reload=0

echo "=== 1. 自動の再開の仕組み"
# 先に止める（ヘッドレスセッションを止めたときに、再開されないように）
if systemctl is-enabled --quiet "$resume_path" 2>/dev/null || systemctl is-active --quiet "$resume_path" 2>/dev/null; then
  systemctl disable --now "$resume_path"
  echo "無効にして止めました：$resume_path"
else
  echo "変更なし：$resume_path は無効"
fi
systemctl stop "$resume_svc" 2>/dev/null || true
others=$(systemctl list-unit-files --no-legend 'y2-remote-headless-resume@*.path' 2>/dev/null | awk '$2 == "enabled"' | wc -l)
if ((others == 0)); then
  for f in /etc/systemd/system/y2-remote-headless-resume@.path /etc/systemd/system/y2-remote-headless-resume@.service; do
    if [[ -f $f ]]; then
      rm -f "$f"
      echo "消しました：$f"
      reload=1
    fi
  done
  if [[ -f /usr/local/libexec/y2-remote/headless-resume ]]; then
    rm -f /usr/local/libexec/y2-remote/headless-resume
    rmdir --ignore-fail-on-non-empty /usr/local/libexec/y2-remote
    echo "消しました：/usr/local/libexec/y2-remote/headless-resume"
  fi
  rm -rf /run/y2-remote-headless-resume
else
  echo "ほかのユーザーのインスタンスが有効なため、共通のファイルは残しました"
fi

echo "=== 2・3. ヘッドレスセッション"
if systemctl is-enabled --quiet "$unit" 2>/dev/null; then
  systemctl disable "$unit"
  echo "無効にしました：$unit"
else
  echo "変更なし：$unit は無効"
fi
if ((keep)); then
  echo "止めません（--keep-running）。動作中なら、次回の起動まで、または sudo systemctl stop $unit まで続きます"
elif [[ $(systemctl show "$unit" -p ActiveState --value) =~ ^(active|activating|reloading)$ ]]; then
  systemctl stop "$unit"
  echo "止めました：$unit（ヘッドレスセッションは終了しました）"
else
  echo "変更なし：$unit は止まっている"
fi

echo "=== 4. 旧方式のドロップイン"
if [[ -f $legacy_dropin ]]; then
  if grep -q '^# y2-remote' "$legacy_dropin"; then
    rm -f "$legacy_dropin"
    rmdir --ignore-fail-on-non-empty "$(dirname "$legacy_dropin")"
    echo "消しました：$legacy_dropin"
    reload=1
  else
    echo "注意：$legacy_dropin は y2-remote が置いたものではないため、残しました" >&2
  fi
else
  echo "変更なし：ない"
fi
((reload)) && systemctl daemon-reload
systemctl reset-failed "$unit" "$resume_svc" 2>/dev/null || true
