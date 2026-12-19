#!/usr/bin/env bash
# 蓋のスイッチを logind に無視させる（電池・AC 電源・ドック接続のすべてで ignore）。任意（contrib/system/README.md）。
# **root で実行する**（sudo ./contrib/system/lid-ignore.sh [--restore]）。何度実行してもよい（冪等）。
# 状態を見るだけなら root は不要：./contrib/system/lid-ignore.sh --status
#
# 目的：蓋を閉じたノート PC（または蓋のセンサーが誤って「閉」と報告する機械）で、ヘッドレスセッションがロックされたり、
# サスペンドして遠隔から使えなくなったりしないようにする。
#
#   変更するもの：/etc/systemd/logind.conf.d/70-y2-remote-lid-ignore.conf を置く（HandleLidSwitch・
#     HandleLidSwitchExternalPower・HandleLidSwitchDocked を ignore）。既存の設定（logind.conf や、
#     名前の順で前に読まれる logind.conf.d のファイル）は書き換えず、後に読まれるこのファイルで上書きする
#   反映：systemctl reload systemd-logind（Type=notify-reload なので SIGHUP で設定を読み直すだけ。logind は
#     再起動しないので、セッション（ヘッドレスセッションを含む）は切れない）。restart は使わない
#   --restore：このファイルを消して reload する（それまでの設定の値に戻る）
#
# 触らないもの：ほかの logind の設定ファイル、udev の規則、GNOME の設定。
# 注意：本当に蓋を閉じても眠らない（熱と電池に注意）。libinput が蓋の状態でトラックパッドを止めるのは直らない。
set -euo pipefail

dir=/etc/systemd/logind.conf.d
file=$dir/70-y2-remote-lid-ignore.conf
keys=(HandleLidSwitch HandleLidSwitchExternalPower HandleLidSwitchDocked)

content() {
  cat <<'EOF'
# y2-remote：蓋のスイッチを無視する（電池・AC 電源・ドック接続のすべて）。
# ヘッドレスセッションのロックやサスペンドが起きないようにする。名前の順で前に読まれる設定を上書きする。
# 作成：contrib/system/lid-ignore.sh  元に戻す：sudo ./contrib/system/lid-ignore.sh --restore
[Login]
HandleLidSwitch=ignore
HandleLidSwitchExternalPower=ignore
HandleLidSwitchDocked=ignore
EOF
}

prop() {
  busctl get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager "$1" |
    sed 's/^s //; s/"//g'
}
logind_pid() { systemctl show -p MainPID --value systemd-logind.service; }
nsessions() { loginctl list-sessions --no-legend | wc -l; }

status() {
  echo "logind の実際の値："
  local k
  for k in "${keys[@]}"; do printf '  %-30s %s\n' "$k" "$(prop "$k")"; done
  echo "  LidClosed=$(busctl get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager LidClosed | sed 's/^b //')、OnExternalPower=$(busctl get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager OnExternalPower | sed 's/^b //')、logind の PID $(logind_pid)"
  echo "ドロップイン（$dir）："
  if [[ -d $dir ]] && compgen -G "$dir/*.conf" >/dev/null; then
    local f
    for f in "$dir"/*.conf; do echo "  $(basename "$f")"; done
  else
    echo "  （なし）"
  fi
  if systemd-inhibit --list --no-pager --no-legend 2>/dev/null | grep -q handle-lid-switch; then
    echo "  注意：handle-lid-switch の inhibitor がある（logind の設定より優先される）"
  fi
}

# 期待する値になっているかを返す（want は ignore か、--restore の後なら空＝確かめない）
check_all() {
  local want=$1 k v ok=0
  for k in "${keys[@]}"; do
    v=$(prop "$k")
    if [[ $v == "$want" ]]; then echo "  ✔ $k=$v"; else echo "  ✘ $k=$v（期待 $want）" >&2; ok=1; fi
  done
  return $ok
}

reload_logind() {
  local pid0 n0 pid1 n1
  pid0=$(logind_pid); n0=$(nsessions)
  systemctl reload systemd-logind.service
  sleep 1
  pid1=$(logind_pid); n1=$(nsessions)
  echo "systemctl reload systemd-logind：PID $pid0 → $pid1、セッションの数 $n0 → $n1"
  if [[ $pid0 != "$pid1" ]]; then echo "✘ logind の PID が変わった（再起動された）" >&2; return 1; fi
  if [[ $n0 != "$n1" ]]; then echo "✘ セッションの数が変わった" >&2; return 1; fi
}

case ${1:-} in
  --status)
    status
    exit 0
    ;;
  --print) # 置く内容を表示するだけ（試験用。root 不要）
    content
    exit 0
    ;;
  "" | --restore) ;;
  *)
    echo "使い方: sudo $0 [--restore]   状態を見るだけ: $0 --status" >&2
    exit 2
    ;;
esac

if ((EUID != 0)); then
  echo "root で実行してください（sudo $0 ${*:-}）。状態を見るだけなら $0 --status" >&2
  exit 1
fi

case ${1:-} in
  "")
    tmp=$(mktemp)
    trap 'rm -f "$tmp"' EXIT
    content >"$tmp"
    if [[ -f $file ]] && cmp -s "$tmp" "$file"; then
      echo "変更なし：$file は同じ内容"
    else
      install -d -m 0755 "$dir"
      install -m 0644 -o root -g root "$tmp" "$file"
      echo "置きました：$file"
    fi
    # ファイルが同じでも、logind が読み直していなければ反映する（値で判断する）
    if check_all ignore >/dev/null 2>&1; then
      echo "変更なし：logind はすでに ignore で動いている"
    else
      reload_logind
    fi
    check_all ignore
    echo "✔ 蓋のスイッチは無視される（電池・AC 電源・ドック接続）"
    ;;
  --restore)
    if [[ -f $file ]]; then
      rm -f "$file"
      echo "消しました：$file"
      reload_logind
    elif check_all ignore >/dev/null 2>&1; then
      # ファイルは消えているが、logind が読み直していない（前の値のまま）
      echo "$file はないが、logind は ignore のまま。読み直させる"
      reload_logind
    else
      echo "変更なし：$file はない"
    fi
    status
    echo "（logind.conf などの、それまでの設定の値に戻る）"
    ;;
esac
