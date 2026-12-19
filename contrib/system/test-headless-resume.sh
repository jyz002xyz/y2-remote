#!/usr/bin/env bash
# contrib/system/headless-resume.sh（ヘッドレスセッションの再開の判定）と scripts/is-headless-session.sh（helper-linux を
# 起動するかの判定）の単体テスト。logind（loginctl）と systemctl を偽物にし、実際のシステムには触れない。
# 使い方: ./contrib/system/test-headless-resume.sh
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1
root=$(pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/y2-resume-test.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
fail=0

# 偽の loginctl：$FAKE/sessions の各行「ID UID USER SEAT TYPE CLASS STATE」を返す
cat >"$tmp/loginctl" <<'F'
#!/usr/bin/env bash
db=$FAKE/sessions
case $1 in
  list-sessions) awk '{print $1, $2, $3, $4}' "$db" ;;
  show-user)
    awk -v u="$2" '$3 == u {printf "%s ", $1}' "$db"
    echo
    ;;
  show-session)
    sid=$2
    prop=$4
    line=$(awk -v s="$sid" '$1 == s' "$db")
    [[ -n $line ]] || exit 1
    read -r _ _ _ seat type class state <<<"$line"
    [[ $seat == - ]] && seat=
    case $prop in Type) echo "$type" ;; Class) echo "$class" ;; State) echo "$state" ;; Seat) echo "$seat" ;; esac
    ;;
esac
F
# 偽の systemctl：$FAKE/enabled（あれば有効）、$FAKE/active（ActiveState）。start は $FAKE/starts に記録し active にする。
# $FAKE/fail に数 N があれば、最初の N 回の start は失敗して failed にする（GDM が拒否した場合）。
# $FAKE/limited があれば、failed の間の start を拒否する（systemd の開始の上限。reset-failed で消える）
cat >"$tmp/systemctl" <<'F'
#!/usr/bin/env bash
case $1 in
  is-enabled) [[ -e $FAKE/enabled ]] ;;
  show) cat "$FAKE/active" 2>/dev/null || echo inactive ;;
  reset-failed)
    echo "reset-failed" >>"$FAKE/calls"
    rm -f "$FAKE/limited"
    echo inactive >"$FAKE/active"
    ;;
  start)
    if [[ -e $FAKE/limited ]]; then
      echo "start-refused" >>"$FAKE/calls"
      exit 1
    fi
    sleep 0.2
    echo "$2" >>"$FAKE/starts"
    n=$(cat "$FAKE/fail" 2>/dev/null || echo 0)
    if ((n > 0)); then
      echo $((n - 1)) >"$FAKE/fail"
      echo failed >"$FAKE/active"
    else
      echo active >"$FAKE/active"
    fi
    ;;
esac
F
chmod +x "$tmp/loginctl" "$tmp/systemctl"

# setup：$1=セッションの行（; 区切り）、$2=enabled（1/0）、$3=ActiveState
setup() {
  export FAKE=$tmp/case
  rm -rf "$FAKE"
  mkdir -p "$FAKE/state"
  tr ';' '\n' <<<"$1" | sed '/^$/d' >"$FAKE/sessions"
  [[ $2 == 1 ]] && touch "$FAKE/enabled"
  echo "$3" >"$FAKE/active"
}
run_resume() {
  LOGINCTL="$tmp/loginctl" SYSTEMCTL="$tmp/systemctl" STATE_DIR="$FAKE/state" SETTLE=${SETTLE:-0} \
    VERIFY=0 RETRY_WAIT=0 "$root/contrib/system/headless-resume.sh" alice 2>>"$FAKE/log"
}
starts() { [[ -f $FAKE/starts ]] && wc -l <"$FAKE/starts" || echo 0; }
check() { # $1=名前、$2=期待する開始の回数
  local n
  n=$(starts)
  if [[ $n == "$2" ]]; then
    echo "✔ $1（開始 $n 回）"
  else
    echo "✘ $1：開始 $n 回（期待 $2）" >&2
    sed 's/^/    /' "$FAKE/log" >&2
    fail=1
  fi
}

seat0="2 1000 alice seat0 wayland user active"
ssh="3 1000 alice - tty user active"
mgr="1 1000 alice - unspecified manager active"
other="9 1001 bob seat0 wayland user active"

setup "$seat0;$ssh;$mgr" 1 inactive; run_resume
check "seat0 でログイン中（active）は開始しない" 0
setup "2 1000 alice seat0 wayland user online;$ssh" 1 inactive; run_resume
check "seat0 のセッションが online（ロック画面など）でも開始しない" 0
setup "2 1000 alice seat0 x11 user active" 1 inactive; run_resume
check "X11 のセッションも数える" 0
setup "$ssh;$mgr;$other" 1 inactive; run_resume
check "ローカルのセッションがなく（SSH と別のユーザーだけ）、ユニットが止まっていれば開始する" 1
setup "2 1000 alice seat0 wayland user closing;$ssh" 1 inactive; run_resume
check "ログアウトの途中（closing）のセッションは数えずに開始する" 1
setup "" 1 failed; run_resume
check "セッションが何もなく、ユニットが failed でも開始する" 1
setup "$ssh" 1 active; run_resume
check "ヘッドレスセッションのユニットが動いていれば開始しない" 0
setup "$ssh" 1 activating; run_resume
check "ユニットが activating なら開始しない" 0
setup "$ssh" 0 inactive; run_resume
check "ユニットが無効（teardown の後など）なら開始しない" 0
setup "5 1000 alice - wayland user active" 1 inactive; run_resume
check "別のヘッドレスセッション（席なし）が動いていれば開始しない" 0
if grep -q '^<5>' "$tmp/case/log" 2>/dev/null; then
  echo "✘ 何もしなかったのに notice のログがある" >&2
  fail=1
fi

# 何もしなかったときはログを書かない・開始したときだけ notice
setup "$seat0" 1 inactive; run_resume
if [[ -s $FAKE/log ]]; then
  echo "✘ 何もしなかったときにログを書いた: $(cat "$FAKE/log")" >&2
  fail=1
else
  echo "✔ 何もしなかったときはログを書かない"
fi
setup "$ssh" 1 inactive; run_resume
if grep -q '^<5>.*開始しました' "$FAKE/log"; then echo "✔ 開始したときは notice のログ"; else
  echo "✘ 開始のログがない" >&2
  fail=1
fi

# 変化が続いて同時に起動されても、開始は 1 回（flock で直列にし、後のほうはユニットが active なので開始しない）
setup "$ssh" 1 inactive
for _ in 1 2 3 4; do SETTLE=0.1 run_resume & done
wait
check "同時に 4 回起動されても開始は 1 回" 1

# 繰り返しの上限：直近 10 分に 3 回開始していれば見合わせ、10 分より前の記録は数えない
setup "$ssh" 1 inactive
now=$(date +%s)
printf '%s\n' $((now - 100)) $((now - 200)) $((now - 300)) >"$FAKE/state/alice.starts"
run_resume
check "直近 10 分に 3 回開始していれば見合わせる" 0
if grep -q '^<3>.*見合わせ' "$FAKE/log"; then echo "✔ 見合わせたときは err のログ"; else
  echo "✘ 見合わせのログがない" >&2
  fail=1
fi
setup "$ssh" 1 inactive
printf '%s\n' $((now - 100)) $((now - 700)) $((now - 800)) >"$FAKE/state/alice.starts"
run_resume
check "10 分より前の開始は数えない" 1
if [[ $(wc -l <"$FAKE/state/alice.starts") == 2 ]]; then echo "✔ 古い記録は消える（2 件）"; else
  echo "✘ 開始の記録: $(cat "$FAKE/state/alice.starts")" >&2
  fail=1
fi

# 開始と確認（2026-12-15 の 1 回目のログアウトでの失敗：GDM が拒否し、ユニットの再試行で開始の上限に達した）
setup "$ssh" 1 failed
touch "$FAKE/limited"
run_resume
check "開始の上限で failed のままなら、reset-failed してから開始する" 1
if grep -q reset-failed "$FAKE/calls" && ! grep -q start-refused "$FAKE/calls" 2>/dev/null; then
  echo "✔ reset-failed の後に開始した"
else
  echo "✘ reset-failed の呼び出し: $(cat "$FAKE/calls" 2>/dev/null)" >&2
  fail=1
fi
setup "$ssh" 1 inactive
echo 2 >"$FAKE/fail"
run_resume
check "開始の直後に失敗したら再試行し、3 回目で開始できる" 3
if grep -q '^<5>.*開始しました（3 回目の試行）' "$FAKE/log" && [[ $(wc -l <"$FAKE/state/alice.starts") == 1 ]]; then
  echo "✔ 開始できたときだけ notice、開始の記録は 1 件"
else
  echo "✘ ログか記録: $(cat "$FAKE/log")" >&2
  fail=1
fi
setup "$ssh" 1 inactive
echo 5 >"$FAKE/fail"
run_resume
rc=$?
check "3 回とも失敗したら、それ以上は試さない" 3
if [[ $rc == 1 ]] && grep -q '^<3>.*開始できませんでした（3 回試行。最後の状態は failed）' "$FAKE/log" && ! grep -q '^<5>' "$FAKE/log"; then
  echo "✔ 開始できなかったときは err（notice なし）、終了コード 1"
else
  echo "✘ 終了コード $rc、ログ: $(cat "$FAKE/log")" >&2
  fail=1
fi

# 不正なユーザー名
setup "$ssh" 1 inactive
LOGINCTL="$tmp/loginctl" SYSTEMCTL="$tmp/systemctl" STATE_DIR="$FAKE/state" SETTLE=0 \
  "$root/contrib/system/headless-resume.sh" '../x' 2>"$FAKE/log"
rc=$?
if [[ $rc == 2 ]] && [[ $(starts) == 0 ]]; then echo "✔ 不正なユーザー名は拒否する"; else
  echo "✘ 不正なユーザー名: 終了コード $rc" >&2
  fail=1
fi

# is-headless-session.sh：自分（id -u）のセッションで判定する
me=$(id -u)
ish() {
  setup "$1" 1 inactive
  sed -i "s/ 1000 alice / $me $(id -un) /" "$FAKE/sessions"
  LOGINCTL="$tmp/loginctl" "$root/scripts/is-headless-session.sh" >/dev/null
}
expect_ish() { # $1=名前、$2=セッション、$3=期待する終了コード
  ish "$2"
  local rc=$?
  if [[ $rc == "$3" ]]; then echo "✔ [is-headless] $1"; else
    echo "✘ [is-headless] $1：終了コード $rc（期待 $3）" >&2
    fail=1
  fi
}
expect_ish "席のない wayland のセッションだけなら起動する" "5 1000 alice - wayland user active;$ssh" 0
expect_ish "seat0 のセッションでは起動しない" "$seat0;$ssh" 1
expect_ish "seat0 と席なしの両方があれば起動しない" "$seat0;5 1000 alice - wayland user active" 1
expect_ish "SSH だけでは起動しない" "$ssh;$mgr" 1
expect_ish "closing のヘッドレスセッションでは起動しない" "5 1000 alice - wayland user closing" 1

((fail == 0)) && echo "結果: 成功" || echo "結果: 失敗" >&2
exit "$fail"
