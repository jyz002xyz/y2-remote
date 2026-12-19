#!/usr/bin/env bash
# このユーザーのグラフィカルなセッションが「席のないセッション（GDM のヘッドレスセッション）」だけなら 0、
# そうでなければ 1 を返す（読み取りのみ）。deploy/systemd-user/y2-remote-helper.service の ExecCondition で使う
# （1 なら helper-linux を起動しない。seat0 のローカルのセッションでは起動しないため。2026-12-15 決定）。
# 数えるのは、種類が wayland・x11・mir で、状態が active か online のセッション（closing は数えない）。
# -v で判定の理由を表示する。試験用の上書き：LOGINCTL（scripts/test-headless-resume.sh）
set -uo pipefail
LOGINCTL=${LOGINCTL:-loginctl}
verbose=0
[[ ${1:-} == -v ]] && verbose=1
user=$(id -un)
headless=0
seated=0
for sid in $($LOGINCTL show-user "$user" -p Sessions --value 2>/dev/null); do
  type=$($LOGINCTL show-session "$sid" -p Type --value 2>/dev/null) || continue
  case $type in wayland | x11 | mir) ;; *) continue ;; esac
  case $($LOGINCTL show-session "$sid" -p State --value 2>/dev/null) in active | online) ;; *) continue ;; esac
  seat=$($LOGINCTL show-session "$sid" -p Seat --value 2>/dev/null)
  if [[ -z $seat ]]; then
    headless=1
    ((verbose)) && echo "セッション $sid：席なし（$type）"
  else
    seated=1
    ((verbose)) && echo "セッション $sid：$seat（$type）"
  fi
done
if ((headless && !seated)); then
  ((verbose)) && echo "→ ヘッドレスセッション（helper-linux を起動する）"
  exit 0
fi
((verbose)) && echo "→ ヘッドレスセッションではない（helper-linux を起動しない）"
exit 1
