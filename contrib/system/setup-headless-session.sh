#!/usr/bin/env bash
# フェーズ2b：GDM のヘッドレスセッション（gnome-headless-session@<ユーザー>.service）を有効にする。
# **root で実行する**（sudo ./contrib/system/setup-headless-session.sh [--auto-resume] [ユーザー]）。何度実行してもよい（冪等）。
#
# 行うこと
#   1. 前提の確認（読み取りのみ）：ユニット gnome-headless-session@.service がある、GDM の polkit の規則（20-gdm.rules）が
#      そのユニットからのセッションの作成を許可している、Ubuntu のセッションがヘッドレスで動ける（X-GDM-CanRunHeadless=true）
#   2. --auto-resume のときだけ、ローカルのセッションが終わったときにヘッドレスセッションを再開する仕組みを入れる
#      （イベント駆動。2026-12-15 決定）
#      - /usr/local/libexec/y2-remote/headless-resume（contrib/system/headless-resume.sh の複製。root の所有、0755）
#      - /etc/systemd/system/y2-remote-headless-resume@.path（/run/systemd/sessions の変化を見張る）
#      - /etc/systemd/system/y2-remote-headless-resume@.service（判定して、必要なときだけ開始する oneshot）
#      - systemctl enable --now y2-remote-headless-resume@<ユーザー>.path
#      ローカルでログインしている間は何もせず、ログも残さない。ヘッドレスセッションのユニットには Restart=always を付けない
#   3. systemctl enable gnome-headless-session@<ユーザー>.service（graphical.target から起動＝次回の起動から自動）
#   4. そのユーザーのグラフィカルなセッション（seat0 のローカルのログインなど）がなければ、すぐに開始する。
#      あれば開始しない（GDM が「既にセッションがある」として拒否するため）
#
# 変更しないもの：GDM の設定（/etc/gdm3/custom.conf）、gnome-remote-desktop（RDP）、ufw、ユーザーの設定。
# 元に戻すには contrib/system/teardown-headless-session.sh を使う。
set -euo pipefail
repo=$(cd "$(dirname "$0")/../.." && pwd)

auto_resume=0
user=""
for a in "$@"; do
  case $a in
    --auto-resume) auto_resume=1 ;;
    -h | --help)
      sed -n '2,24p' "$0"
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
if [[ -z $user || $user == root ]]; then
  echo "ヘッドレスセッションを使うユーザーを指定してください（例：sudo $0 --auto-resume alice）" >&2
  exit 2
fi
if ! id -u "$user" >/dev/null 2>&1 || [[ ! $user =~ ^[a-z_][a-z0-9_-]*$ ]]; then
  echo "ユーザー $user がいないか、名前が想定外です" >&2
  exit 1
fi
unit="gnome-headless-session@$user.service"
resume_path="y2-remote-headless-resume@$user.path"
libexec=/usr/local/libexec/y2-remote/headless-resume
legacy_dropin="/etc/systemd/system/$unit.d/y2-remote.conf"

echo "=== 1. 前提の確認"
if ! systemctl cat gnome-headless-session@.service >/dev/null 2>&1; then
  echo "gnome-headless-session@.service がありません（GDM 49 以降が必要）" >&2
  exit 1
fi
echo "✔ gnome-headless-session@.service がある（GDM $(dpkg-query -W -f '${Version}' gdm3 2>/dev/null || echo 不明)）"
if grep -q 'gnome-headless-session@' /usr/share/polkit-1/rules.d/20-gdm.rules 2>/dev/null; then
  echo "✔ GDM の polkit の規則が、このユニットからのセッションの作成を許可している"
else
  echo "✘ GDM の polkit の規則（/usr/share/polkit-1/rules.d/20-gdm.rules）にヘッドレスセッションの許可がありません" >&2
  exit 1
fi
if grep -qx 'X-GDM-CanRunHeadless=true' /usr/share/wayland-sessions/ubuntu.desktop 2>/dev/null; then
  echo "✔ Ubuntu のセッションはヘッドレスで動ける（X-GDM-CanRunHeadless=true）"
else
  echo "✘ /usr/share/wayland-sessions/ubuntu.desktop に X-GDM-CanRunHeadless=true がありません" >&2
  exit 1
fi

# place <元> <先> <モード>：内容が違うときだけ root の所有で置く。置いたら 0、同じなら 1
place() {
  if [[ -f $2 ]] && cmp -s "$1" "$2"; then
    echo "変更なし：$2"
    return 1
  fi
  install -D -o root -g root -m "$3" "$1" "$2"
  echo "置きました：$2"
}

echo "=== 2. ローカルのセッションが終わったときの自動の再開（--auto-resume）"
reload=0
if [[ -f $legacy_dropin ]] && grep -q '^# y2-remote' "$legacy_dropin"; then
  # 旧方式（Restart=always）のドロップイン。2026-12-15 にイベント駆動の方式へ変えたため消す
  rm -f "$legacy_dropin"
  rmdir --ignore-fail-on-non-empty "$(dirname "$legacy_dropin")"
  echo "旧方式のドロップインを消しました：$legacy_dropin"
  reload=1
fi
if ((auto_resume)); then
  place "$repo/contrib/system/headless-resume.sh" "$libexec" 0755 || true
  place "$repo/contrib/system/systemd/y2-remote-headless-resume@.path" /etc/systemd/system/y2-remote-headless-resume@.path 0644 && reload=1
  place "$repo/contrib/system/systemd/y2-remote-headless-resume@.service" /etc/systemd/system/y2-remote-headless-resume@.service 0644 && reload=1
fi
((reload)) && systemctl daemon-reload
if ((auto_resume)); then
  if systemctl is-enabled --quiet "$resume_path" 2>/dev/null && systemctl is-active --quiet "$resume_path"; then
    echo "変更なし：$resume_path は有効で動作中"
  else
    systemctl enable --now "$resume_path"
    echo "有効にしました：$resume_path"
  fi
elif systemctl is-enabled --quiet "$resume_path" 2>/dev/null; then
  echo "注意：--auto-resume なしで実行しましたが、以前に有効にした $resume_path は残しています（外すには teardown を使う）"
else
  echo "入れません（ローカルからログアウトした後は、sudo systemctl start $unit か再起動で戻す）"
fi

echo "=== 3. 有効化"
if systemctl is-enabled --quiet "$unit" 2>/dev/null; then
  echo "変更なし：$unit は有効"
else
  systemctl enable "$unit"
  echo "有効にしました：$unit（次回の起動から自動で始まる）"
fi

echo "=== 4. 開始"
graphical=()
for s in $(loginctl show-user "$user" -p Sessions --value 2>/dev/null); do
  t=$(loginctl show-session "$s" -p Type --value 2>/dev/null) || continue
  st=$(loginctl show-session "$s" -p State --value 2>/dev/null) || continue
  [[ $t =~ ^(wayland|x11|mir)$ && $st =~ ^(active|online)$ ]] && graphical+=("$s")
done
if systemctl is-active --quiet "$unit"; then
  echo "変更なし：$unit は動作中"
elif ((${#graphical[@]} > 0)); then
  echo "$user のグラフィカルなセッション（${graphical[*]}）があるため、開始しません。"
  if ((auto_resume)); then
    echo "ローカルからログアウトすると、自動で始まります（$resume_path）。"
  else
    echo "ローカルからログアウトした後に「sudo systemctl start $unit」を実行するか、再起動してください。"
  fi
else
  # 開始の上限に達して failed のままだと、開始の要求が拒否されるため
  systemctl reset-failed "$unit" 2>/dev/null || true
  systemctl start "$unit"
  echo "開始しました：$unit"
fi
echo
systemctl --no-pager --lines=5 status "$unit" || true
