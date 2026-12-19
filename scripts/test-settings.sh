#!/usr/bin/env bash
# 設定の変更（docs/SETTINGS.md）の結合試験。一時ディレクトリを XDG_* にしたゲートウェイを別ポート・別ソケットで起動し、
# y2-remotectl で次を確かめる（常駐のゲートウェイには触れない）。
#   1. 即時の項目の変更（PID は変わらない、設定ファイルに書かれる）
#   2. 断る変更（1024 未満のポート、待ち受けと ICE が同じ、ほかのプログラムが使っているポート、--yes なしで端末でない）
#   3. 待ち受けのポートの変更 → 同じ PID のまま新しいポートで起動、許可 Origin が追従、確定で残る
#   4. 確定がなければ期限で元に戻る
#   5. 取り消し（config revert）で元に戻る
#   6. 新しい設定で起動できない（ポートがふさがれた）ときは、すぐ元に戻る
#   7. ゲートウェイが止まっているときの recover
#   8. GUI（y2-remote-settings）の読み出しと、gtk4-broadwayd があれば画面の操作
#   9. 監査ログ（変更の記録に、変えた項目と前後の値がある）
#
# 使い方: ./scripts/test-settings.sh   （ポートは既定 18600〜18640。Y2_TEST_SETTINGS_PORT で変える）
set -euo pipefail
cd "$(dirname "$0")/.."
base=${Y2_TEST_SETTINGS_PORT:-18600}
p1=$base           # 最初の待ち受け
p2=$((base + 10))  # 変更後の待ち受け
p3=$((base + 20))  # 使用中にするポート
p4=$((base + 30))  # 起動できなくするポート
ice=$((base + 1))

tmp=$(mktemp -d /tmp/y2-test-settings.XXXXXX)
bin="$tmp/bin"
mkdir -p "$bin" "$tmp/config"
mkdir -m 700 "$tmp/run"
envs=(XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config" XDG_STATE_HOME="$tmp/state")
conf="$tmp/config/gateway.conf"
pids=()
# shellcheck disable=SC2329 # trap から呼ばれる
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

fail() {
  echo "NG: $*" >&2
  echo "--- gateway.log（末尾）" >&2
  tail -n 40 "$tmp/gateway.log" >&2 || true
  exit 1
}
ok() { echo "OK: $*"; }

CGO_ENABLED=0 go build -o "$bin/gateway" ./gateway/cmd/gateway
CGO_ENABLED=0 go build -o "$bin/y2-remotectl" ./gateway/cmd/y2-remotectl
ctl() { env "${envs[@]}" "$bin/y2-remotectl" "$@" </dev/null; }

answers() { # ポート $1 で HTTP が答えるか
  curl -fsS -o /dev/null -m 2 -H "Host: localhost:$1" "http://127.0.0.1:$1/" 2>/dev/null
}
wait_answer() {
  for _ in $(seq 1 100); do answers "$1" && return 0; sleep 0.1; done
  return 1
}
status_json() { ctl status --json; }
field() { python3 -c 'import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1], {}, {"d": d}))' "$1"; }

# ポートをふさぐ（TCP で待ち受けるだけのプロセス）
hold_port() {
  python3 -c 'import socket,sys,time
s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen(); time.sleep(600)' "$1" &
  pids+=($!)
  sleep 0.3
}

cat >"$conf" <<EOF
# 試験用の設定ファイル（コメントは残ること）
listen = 127.0.0.1:$p1
ice-port = $ice
EOF
chmod 600 "$conf"
cp "$conf" "$tmp/conf.orig"

start_gateway() {
  env "${envs[@]}" "$@" "$bin/gateway" -config "$conf" -web web -settings-trial 8s >>"$tmp/gateway.log" 2>&1 &
  gw=$!
  pids+=("$gw")
  wait_answer "$p1" || fail "ゲートウェイが起動しません"
}
start_gateway Y2_TEST_RESTART_DELAY=1500ms
pid0=$(status_json | field 'd["pid"]')
[[ $pid0 == "$gw" ]] || fail "status の PID $pid0 が起動したプロセス $gw と違います"
ok "ゲートウェイを起動（PID $gw、ポート $p1）"

# 1. 即時の項目
ctl config set idle-timeout=10m client-low-latency=false >/dev/null || fail "即時の項目を変えられません"
grep -qx 'idle-timeout = 10m0s' "$conf" || fail "設定ファイルに書かれていません"
grep -q '^# 試験用の設定ファイル' "$conf" || fail "コメントが消えました"
[[ $(ctl config get idle-timeout) == 10m0s ]] || fail "config get の値"
[[ $(status_json | field 'd["pid"]') == "$gw" ]] || fail "即時の変更で PID が変わりました"
ctl config unset idle-timeout client-low-latency >/dev/null || fail "unset できません"
cmp -s "$conf" "$tmp/conf.orig" || fail "unset で元の内容に戻りません"
ok "即時の項目の変更と、既定に戻す（PID は同じ）"

# 2. 断る変更
set +e
ctl config set listen=127.0.0.1:80 --yes >/dev/null 2>&1; c1=$?
ctl config set ice-port="$p1" --yes >/dev/null 2>&1; c2=$?
hold_port "$p3"
out=$(ctl config set listen=127.0.0.1:"$p3" --yes 2>&1); c3=$?
ctl config set ice-port=$((base + 5)) >/dev/null 2>&1; c4=$?
ctl config set web=/tmp >/dev/null 2>&1; c5=$?
set -e
[[ $c1 == 2 ]] || fail "1024 未満のポートが通りました（$c1）"
[[ $c2 == 2 ]] || fail "待ち受けと同じ ICE のポートが通りました（$c2）"
[[ $c3 == 2 && $out == *ほかのプログラム* ]] || fail "使用中のポートが通りました（$c3）: $out"
[[ $c4 == 2 ]] || fail "端末でないのに --yes なしで再起動が要る変更が進みました（$c4）"
[[ $c5 == 2 ]] || fail "変えられない項目が通りました（$c5）"
cmp -s "$conf" "$tmp/conf.orig" || fail "断った変更が設定ファイルに書かれました"
ok "断る変更（1024 未満・ICE と同じ・使用中・確認なし・変えられない項目）"

# 3. 待ち受けのポートの変更と確定
out=$(ctl config set listen=127.0.0.1:"$p2" --yes) || fail "ポートを変えられません: $out"
[[ $out == *新しい設定で起動しました* ]] || fail "新しい設定での起動を知らせません: $out"
answers "$p2" || fail "新しいポート $p2 で答えません"
answers "$p1" && fail "古いポート $p1 で答えます"
st=$(status_json)
[[ $(field 'd["pid"]' <<<"$st") == "$gw" ]] || fail "再起動で PID が変わりました"
[[ $(field 'd["trial"]["phase"]' <<<"$st") == trial ]] || fail "確定待ちになっていません"
field '" ".join(d["urls"])' <<<"$st" | grep -q "http://localhost:$p2" || fail "許可 Origin が新しいポートに追従していません"
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "Host: localhost:$p2" -H "Origin: http://localhost:$p2" \
  -H 'Content-Type: application/json' -d '{}' "http://127.0.0.1:$p2/api/settings/confirm")
[[ $code == 401 ]] || fail "ログインしていない確定の API が $code を返しました（401 のはず）"
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "Host: localhost:$p2" -H "Origin: http://localhost:$p1" \
  -H 'Content-Type: application/json' -d '{}' "http://127.0.0.1:$p2/api/settings/confirm")
[[ $code == 403 ]] || fail "古いポートの Origin が通りました（$code）"
ctl config confirm >/dev/null || fail "確定できません"
[[ $(status_json | field 'd.get("trial")') == None ]] || fail "確定した後も確定待ちです"
grep -qx "listen = 127.0.0.1:$p2" "$conf" || fail "確定した設定が設定ファイルにありません"
ok "ポートの変更（同じ PID で $p2 に。Origin が追従。確定で残る）"

# 戻しておく（確定）
ctl config set listen=127.0.0.1:"$p1" --yes >/dev/null || fail "ポートを戻せません"
ctl config confirm >/dev/null
answers "$p1" || fail "元のポートで答えません"

# 4. 期限で元に戻る
cp "$conf" "$tmp/conf.before"
ctl config set ice-port=$((base + 2)) --yes >/dev/null || fail "ICE のポートを変えられません"
[[ $(status_json | field 'd["trial"]["phase"]') == trial ]] || fail "確定待ちになっていません"
for _ in $(seq 1 120); do
  r=$(status_json 2>/dev/null | field '(d.get("last") or {}).get("reason")' 2>/dev/null || true)
  [[ $r == timeout ]] && break
  sleep 0.25
done
[[ $r == timeout ]] || fail "期限で元に戻りません（$r）"
wait_answer "$p1" || fail "元に戻した後に答えません"
cmp -s "$conf" "$tmp/conf.before" || fail "期限で設定ファイルが元に戻りません"
[[ $(status_json | field 'd["pid"]') == "$gw" ]] || fail "PID が変わりました"
ok "確定がなければ期限（8 秒）で元に戻る"

# 5. 取り消し
ctl config set ice-port=$((base + 3)) --yes >/dev/null || fail "ICE のポートを変えられません"
ctl config revert --yes >/dev/null || fail "取り消せません"
sleep 0.5
wait_answer "$p1" || fail "取り消した後に答えません"
for _ in $(seq 1 40); do
  [[ $(status_json 2>/dev/null | field '(d.get("last") or {}).get("reason")' 2>/dev/null || true) == request ]] && break
  sleep 0.25
done
[[ $(status_json | field 'd["last"]["reason"]') == request ]] || fail "取り消しの記録がありません"
cmp -s "$conf" "$tmp/conf.before" || fail "取り消しで設定ファイルが元に戻りません"
ok "取り消し（config revert）で元に戻る"

# 6. 新しい設定で起動できない（再起動の間にポートをふさぐ）
ctl config set listen=127.0.0.1:"$p4" --yes >"$tmp/ctl6.out" 2>&1 &
ctlpid=$!
for _ in $(seq 1 50); do answers "$p1" || break; sleep 0.05; done
hold_port "$p4"
set +e
wait "$ctlpid"; c6=$?
set -e
if [[ $c6 != 1 ]] || ! grep -q '元の設定に戻しました' "$tmp/ctl6.out"; then
  fail "起動できないのに元に戻ったと知らせません（$c6）: $(cat "$tmp/ctl6.out")"
fi
wait_answer "$p1" || fail "元のポートで答えません"
[[ $(status_json | field 'd["last"]["reason"]') == start_failed ]] || fail "起動できなかった記録がありません"
cmp -s "$conf" "$tmp/conf.before" || fail "起動できなかったのに設定ファイルが元に戻りません"
[[ $(status_json | field 'd["pid"]') == "$gw" ]] || fail "PID が変わりました"
ok "新しい設定で起動できないときは、すぐ元に戻る"

# 7. 止まっているときの recover
ctl config set ice-port=$((base + 4)) --yes >/dev/null || fail "ICE のポートを変えられません"
kill "$gw"
for _ in $(seq 1 50); do kill -0 "$gw" 2>/dev/null || break; sleep 0.1; done
grep -q "ice-port = $((base + 4))" "$conf" || fail "変更が書かれていません"
out=$(ctl recover) || fail "recover できません: $out"
cmp -s "$conf" "$tmp/conf.before" || fail "recover で元に戻りません"
[[ ! -e $tmp/state/y2-remote/settings-pending.json ]] || fail "確定待ちの状態が残りました"
start_gateway
[[ $(status_json | field 'd.get("trial")') == None ]] || fail "recover の後も確定待ちです"
ok "ゲートウェイが止まっているときの recover"

# 8. GUI（y2-remote-settings）：GTK に依存しない部分で読み書きし、gtk4-broadwayd があれば画面も動かす
gui=settings-gui
out=$(env PYTHONDONTWRITEBYTECODE=1 "${envs[@]}" python3 "$gui/y2-remote-settings" --list) || fail "y2-remote-settings --list が失敗しました"
grep -q "^listen = 127.0.0.1:$p1" <<<"$out" || fail "y2-remote-settings --list の内容: $out"
ok "y2-remote-settings --list（GTK を使わない読み出し）"
if command -v gtk4-broadwayd >/dev/null && /usr/bin/python3 -c 'import gi; gi.require_version("Adw", "1")' 2>/dev/null; then
  bd=":$((base % 100 + 40))"
  env "${envs[@]}" gtk4-broadwayd "$bd" >"$tmp/broadway.log" 2>&1 &
  pids+=($!)
  sleep 0.5
  env -u DBUS_SESSION_BUS_ADDRESS PYTHONDONTWRITEBYTECODE=1 "${envs[@]}" GDK_BACKEND=broadway BROADWAY_DISPLAY="$bd" /usr/bin/python3 "$gui/tests/gui_smoke.py" \
    "$tmp/run/y2-remote/admin.sock" $((base + 7)) >"$tmp/gui.log" 2>&1 || { grep -v "^time=" "$tmp/gui.log" >&2; fail "GUI の操作の試験が失敗しました"; }
  grep -c '^GUI-SELFTEST ok' "$tmp/gui.log" | xargs -I{} echo "  GUI の確認 {} 項目"
  grep -q "ice-port = $((base + 7))" "$conf" || fail "GUI で確定した設定が設定ファイルにありません"
  ctl config set ice-port=$ice client-hud-details=false --yes >/dev/null && ctl config confirm >/dev/null
  ok "GUI の画面の操作（broadway。即時の変更、再起動の確認、確定待ちのダイアログから確定、ゲートウェイがないとき）"
else
  echo "（gtk4-broadwayd か GTK4/libadwaita の Python バインディングがないので、GUI の画面の試験は省きます）"
fi

# 9. 監査ログ
audit="$tmp/state/y2-remote/audit.log"
for ev in settings_change settings_trial settings_confirm; do
  grep -q "\"event\":\"$ev\"" "$audit" || fail "監査ログに $ev がありません"
done
for r in timeout request start_failed; do
  grep -q "\"event\":\"settings_revert\".*\"reason\":\"$r\"" "$audit" || fail "監査ログに取り消し（$r）がありません"
done
grep -q "\"key\":\"listen\",\"old\":\"127.0.0.1:$p1\",\"new\":\"127.0.0.1:$p2\"" "$audit" || fail "監査ログに変更前後の値がありません"
grep -q '"by":"y2-remotectl"' "$audit" || fail "監査ログに by がありません"
ok "監査ログ"
echo "設定の変更の結合試験: すべて OK"
