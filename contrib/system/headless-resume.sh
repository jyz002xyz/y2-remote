#!/usr/bin/env bash
# フェーズ2b：ローカルのセッションが終わったときに、GDM のヘッドレスセッションを再開する（イベント駆動。2026-12-15 決定）。
#
# setup-headless-session.sh --auto-resume が /usr/local/libexec/y2-remote/headless-resume に root の所有で複製し、
# y2-remote-headless-resume@<ユーザー>.service（oneshot）から呼ばれる。そのサービスは
# y2-remote-headless-resume@<ユーザー>.path が /run/systemd/sessions の変化（logind がログイン・ログアウトのたびに
# 更新する）で起動する。
#
# 判定（すべて満たすときだけ gnome-headless-session@<ユーザー>.service を開始する。それ以外は何もせずに正常終了）
#   1. ユニットが有効（enabled）。teardown や手動の disable の後は再開しない
#   2. ユニットが動いていない（active・activating・reloading・deactivating ではない）
#   3. ユーザーに、状態が active か online のグラフィカルな（wayland・x11・mir）セッションがない
#      （GDM が CreateUserDisplay を拒否する条件と同じ。gdm-common.c の find_graphical_sessions）。
#      ログアウトの途中の closing のセッションは数えない（ユーザーのプロセスが残ると closing のまま消えないことが
#      あるため。closing の間に GDM が拒否する場合は、下の「開始と確認」の再試行で拾う）
#   4. 直近 10 分の開始が 3 回未満（ヘッドレスセッションがすぐに落ちる場合の繰り返しを止める）
#
# 開始と確認（2026-12-15 の 1 回目のログアウトでの失敗を受けて追加）
#   ログアウトの直後（ローカルのセッションが closing から消えるまでの間）は、GDM が開始を拒否し、gdm-new-session が
#   すぐに失敗する（「Failed: The connection is closed」、終了コード 70）。ユニットの Restart=on-failure は 100 ms ごとに
#   再試行するので、1 秒もかからずに systemd の開始の上限（10 秒に 5 回）に達し、その後の開始の要求は拒否される。
#   そのため、ユニットが failed なら reset-failed してから開始し、VERIFY 秒後に active であることを確かめる。
#   active でなければ、RETRY_WAIT 秒ずつ待って、合わせて ATTEMPTS 回まで試す。開始の記録（4.）は 1 回の起動で 1 件
#
# 二重の開始を防ぐため、判定から開始までを flock で直列にする。変化が短時間に続く（ログアウト中の複数の更新など）
# ので、最初に SETTLE 秒待ってから判定する（待つ間の変化は、待った後の判定に含まれる）。
# 開始したときは notice、異常は err でログに残す（標準エラーに <5>・<3> を付けて書く。ユニットは
# SyslogLevelPrefix で解釈し、LogLevelMax=notice で、何もしなかったときの通常のログを残さない）。
#
# 使い方: headless-resume <ユーザー>
# 試験用の上書き（contrib/system/test-headless-resume.sh）：LOGINCTL、SYSTEMCTL、STATE_DIR、SETTLE、VERIFY、RETRY_WAIT、NOW
set -uo pipefail

user=${1:-}
LOGINCTL=${LOGINCTL:-loginctl}
SYSTEMCTL=${SYSTEMCTL:-systemctl}
STATE_DIR=${STATE_DIR:-/run/y2-remote-headless-resume}
SETTLE=${SETTLE:-2}
VERIFY=${VERIFY:-3}         # 開始してから active を確かめるまでの秒数
RETRY_WAIT=${RETRY_WAIT:-3} # 開始できなかったときに、次の試行まで待つ秒数
ATTEMPTS=3
WINDOW=600 # 秒
MAX_STARTS=3

notice() { echo "<5>$*" >&2; }
err() { echo "<3>$*" >&2; }

if [[ -z $user || ! $user =~ ^[a-z_][a-z0-9_-]*[$]?$ ]]; then
  err "ユーザー名が不正です: '$user'"
  exit 2
fi
unit="gnome-headless-session@$user.service"
mkdir -p "$STATE_DIR" || {
  err "状態のディレクトリを作れません: $STATE_DIR"
  exit 1
}
exec 9>"$STATE_DIR/$user.lock"
flock 9

sleep "$SETTLE"

# 1. 有効か
$SYSTEMCTL is-enabled --quiet "$unit" 2>/dev/null || exit 0
# 2. 動いていないか
case $($SYSTEMCTL show "$unit" -p ActiveState --value 2>/dev/null) in
  active | activating | reloading | deactivating) exit 0 ;;
esac
# 3. グラフィカルなセッションがないか
for sid in $($LOGINCTL show-user "$user" -p Sessions --value 2>/dev/null); do
  type=$($LOGINCTL show-session "$sid" -p Type --value 2>/dev/null) || continue
  state=$($LOGINCTL show-session "$sid" -p State --value 2>/dev/null) || continue
  case $type in wayland | x11 | mir) ;; *) continue ;; esac
  case $state in active | online) exit 0 ;; esac
done
# 4. 繰り返しの上限
now=${NOW:-$(date +%s)}
hist="$STATE_DIR/$user.starts"
recent=()
if [[ -f $hist ]]; then
  while read -r t; do
    [[ $t =~ ^[0-9]+$ ]] && ((now - t < WINDOW)) && recent+=("$t")
  done <"$hist"
fi
if ((${#recent[@]} >= MAX_STARTS)); then
  err "直近 $((WINDOW / 60)) 分にヘッドレスセッションを ${#recent[@]} 回開始したため、自動の再開を見合わせます（原因を確かめてから sudo systemctl start $unit）"
  exit 0
fi
printf '%s\n' "${recent[@]}" "$now" | grep -E '^[0-9]+$' >"$hist.tmp" && mv "$hist.tmp" "$hist"

state() { $SYSTEMCTL show "$unit" -p ActiveState --value 2>/dev/null; }
for ((i = 1; i <= ATTEMPTS; i++)); do
  if ((i > 1)); then
    sleep "$RETRY_WAIT"
  fi
  # 開始の上限に達して failed のままだと、開始の要求が拒否されるため
  [[ $(state) == failed ]] && $SYSTEMCTL reset-failed "$unit" 2>/dev/null
  $SYSTEMCTL start "$unit" 2>/dev/null
  sleep "$VERIFY"
  st=$(state)
  if [[ $st == active ]]; then
    notice "ローカルのグラフィカルなセッションがないため、ヘッドレスセッション（$unit）を開始しました（$i 回目の試行）"
    exit 0
  fi
done
err "ヘッドレスセッション（$unit）を開始できませんでした（$ATTEMPTS 回試行。最後の状態は $st）"
exit 1
