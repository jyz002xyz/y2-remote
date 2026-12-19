#!/usr/bin/env bash
# scripts/try-settings-gui.sh の試験（画面のない環境で、GUI の起動の直前まで）。
#   1. --no-gui：一時のゲートウェイが起動し、CLI のコマンドが表示され、CLI で状態を読め、終わると片付く
#   2. Ctrl+C（SIGINT）でも、一時のゲートウェイを止めて一時のディレクトリを消す
#   3. 画面がないときは、GUI を開かずに理由を出して片付ける
#   4. 一時のパスが常駐のゲートウェイのパスと重なれば、何も起動せずに止まる
#   5. ポートがふさがっていれば止まる
#   6. 常駐のゲートウェイの管理用ソケットと設定ファイルは変わらない（stat で比べるだけで、開かない）
# 使い方: ./scripts/test-try-settings-gui.sh   （ポートは既定 18820〜18841。Y2_TEST_TRY_PORT）
set -euo pipefail
cd "$(dirname "$0")/.."
port=${Y2_TEST_TRY_PORT:-18820}
work=$(mktemp -d)
pids=()
# shellcheck disable=SC2329 # trap から呼ばれる
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT
fail() {
  echo "NG: $*" >&2
  exit 1
}
ok() { echo "OK: $*"; }

real_admin=${XDG_RUNTIME_DIR:+$XDG_RUNTIME_DIR/y2-remote/admin.sock}
real_admin=${real_admin:-$HOME/.y2-remote/admin.sock}
real_conf=${XDG_CONFIG_HOME:-$HOME/.config}/y2-remote/gateway.conf
snap() { for f in "$real_admin" "$real_conf"; do stat -c '%n %i %Y %s' "$f" 2>/dev/null || echo "$f なし"; done; }
before=$(snap)
try=./scripts/try-settings-gui.sh
tmpdir_of() { grep -o '一時のディレクトリ: .*' "$1" | sed 's/^一時のディレクトリ: //'; }

# 1. --no-gui
Y2_TRY_PORT=$port "$try" --no-gui >"$work/1.out" 2>&1 || { cat "$work/1.out" >&2; fail "--no-gui が失敗しました"; }
grep -q '一時のゲートウェイを起動しました' "$work/1.out" || fail "起動の表示がありません"
grep -q "/bin/ctl status" "$work/1.out" || fail "CLI のコマンドの表示がありません"
grep -q 'ゲートウェイ: 動作中' "$work/1.out" || fail "CLI で状態を読めていません"
grep -q "URL: http://localhost:$port" "$work/1.out" || fail "一時のゲートウェイの URL ではありません"
d=$(tmpdir_of "$work/1.out")
[[ -n $d && ! -e $d ]] || fail "一時のディレクトリが残りました（$d）"
(exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null && fail "一時のゲートウェイが止まっていません"
ok "--no-gui：一時のゲートウェイの起動、CLI のコマンドの表示、CLI での状態の読み出し、片付け"

# 2. Ctrl+C
Y2_TRY_PORT=$port Y2_TRY_HOLD=1 setsid "$try" --no-gui >"$work/2.out" 2>&1 &
tp=$!
pids+=("$tp")
for _ in $(seq 1 300); do grep -q 'Y2_TRY_HOLD' "$work/2.out" && break; sleep 0.1; done
grep -q 'Y2_TRY_HOLD' "$work/2.out" || { cat "$work/2.out" >&2; fail "待ちに入りません"; }
d=$(tmpdir_of "$work/2.out")
[[ -d $d ]] || fail "一時のディレクトリがありません"
kill -INT -- "-$tp"
for _ in $(seq 1 100); do kill -0 "$tp" 2>/dev/null || break; sleep 0.1; done
kill -0 "$tp" 2>/dev/null && fail "Ctrl+C で終わりません"
[[ ! -e $d ]] || fail "Ctrl+C の後に一時のディレクトリが残りました"
(exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null && fail "Ctrl+C の後に一時のゲートウェイが残りました"
grep -q '一時のゲートウェイを止め、一時のディレクトリを消しました' "$work/2.out" || fail "片付けの表示がありません"
ok "Ctrl+C（SIGINT）で一時のゲートウェイを止め、一時のディレクトリを消す"

# 3. 画面がない
set +e
env -u WAYLAND_DISPLAY -u DISPLAY Y2_TRY_PORT="$port" "$try" >"$work/3.out" 2>&1
c=$?
set -e
if [[ $c != 1 ]] || ! grep -qE '画面（WAYLAND_DISPLAY・DISPLAY）がない|バインディングがありません' "$work/3.out"; then
  cat "$work/3.out" >&2
  fail "画面がないときの扱い（$c）"
fi
grep -q '一時のゲートウェイを起動しました' "$work/3.out" || fail "GUI の直前まで進んでいません"
d=$(tmpdir_of "$work/3.out")
[[ ! -e $d ]] || fail "一時のディレクトリが残りました"
ok "画面がないときは、GUI の起動の直前まで進み、理由を出して片付ける"

# 4. パスが重なる
set +e
Y2_TRY_SELFTEST_COLLIDE=1 Y2_TRY_PORT=$port "$try" --no-gui >"$work/4.out" 2>&1
c=$?
set -e
if [[ $c != 1 ]] || ! grep -q '中止: 一時のパス' "$work/4.out"; then
  cat "$work/4.out" >&2
  fail "パスが重なるのに止まりません（$c）"
fi
grep -q 'ビルドしています' "$work/4.out" && fail "パスの確かめより前にビルドしました"
ok "一時のパスが常駐のゲートウェイのパスと重なれば、何も起動せずに止まる"

# 5. ポートがふさがっている
python3 -c 'import socket,sys,time
s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen(); time.sleep(60)' $((port + 20)) &
pids+=($!)
sleep 0.3
set +e
Y2_TRY_PORT=$((port + 20)) "$try" --no-gui >"$work/5.out" 2>&1
c=$?
set -e
if [[ $c != 1 ]] || ! grep -q '中止: ポート' "$work/5.out"; then
  cat "$work/5.out" >&2
  fail "ふさがったポートで止まりません（$c）"
fi
ok "ポートがふさがっていれば止まる"

# 6. 常駐のもの
[[ $(snap) == "$before" ]] || fail "常駐のゲートウェイの管理用ソケットか設定ファイルが変わりました"
ok "常駐のゲートウェイの管理用ソケットと設定ファイルは変わっていない"
echo "try-settings-gui.sh の試験: すべて OK"
