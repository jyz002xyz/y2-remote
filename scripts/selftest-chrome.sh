#!/usr/bin/env bash
# ヘッドレス Chrome の仮想認証器（DevTools Protocol の WebAuthn.addVirtualAuthenticator）で、
# 「enroll → 登録 → ログイン → 映像受信 → 入力往復 → release_all」と、
# iPhone 相当のタッチ操作（タップ・ドラッグ）・文字入力の往復を自動確認する（localhost で実行）。
# 続けて、直接 TLS 構成（自己署名証明書、RP ID は全ホスト共通のドメイン、Origin は待ち受けポート付き）で
# ログイン・映像・入力往復と、証明書の再読み込みを確かめる。
#
# 本物の資格情報・監査ログ・ソケットに触れないよう、一時ディレクトリを XDG_* に設定した
# ゲートウェイとモックヘルパーを別ポート（既定 18443/18444、直接 TLS は 18453/18454）で起動し、終わったら片付ける。
#
# 続けて、無操作の切断（時間を短くしたゲートウェイ）を確かめる（2026-12-19）。
#
# 使い方: ./scripts/selftest-chrome.sh [制限時間の秒数（既定 120。日本語入力の確認を足したので 40 から延ばした）]
set -euo pipefail
cd "$(dirname "$0")/.."
secs=${1:-120}
port=${Y2_SELFTEST_PORT:-18443}
ice_port=$((port + 1))

chrome=$(command -v google-chrome || command -v chromium || command -v chromium-browser || true)
if [[ -z $chrome ]]; then
  echo "Chrome/Chromium が見つかりません" >&2
  exit 1
fi

tmp=$(mktemp -d /tmp/y2-selftest.XXXXXX)
# 実行ファイルは一時ディレクトリに作る（リポジトリの bin/ は常駐のユニットが使うので上書きしない。2026-12-15）
bin="$tmp/bin"
mkdir -p "$bin"
mkdir -m 700 "$tmp/run"
envs=(XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config" XDG_STATE_HOME="$tmp/state")
pids=()
# shellcheck disable=SC2329 # trap から呼ばれる
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  # selftest-cdp が強制終了されたときなどに残った Chrome（このスクリプトのプロファイルを使うものだけ）を止めてから消す
  pkill -KILL -f -- "--user-data-dir=$tmp/chrome/" 2>/dev/null || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 130' INT # Ctrl+C・TERM でも EXIT の trap（後始末）を通る
trap 'exit 143' TERM
# ヘッドレス Chrome の一時プロファイルは、この一時ディレクトリの中にまとめる（selftest-cdp が回ごとに消し、残っても上で消える）
export Y2_SELFTEST_PROFILE_ROOT="$tmp/chrome"
CGO_ENABLED=0 go build -o "$bin/gateway" ./gateway/cmd/gateway
CGO_ENABLED=0 go build -o "$bin/mockhelper" ./mockhelper
CGO_ENABLED=0 go build -o "$bin/selftest-cdp" ./gateway/cmd/selftest-cdp

# -ime-reverted：IBus 方式の確定文字列を受けるたびに「ホストの入力ソースを戻した」と知らせる（知らせが接続ごとに一度だけ出ることの確認）
env "${envs[@]}" "$bin"/mockhelper -ime-reverted >"$tmp/mock.log" 2>&1 &
pids+=($!)
# -debug：文字入力の経路（入力メッセージの src）をログに出させて確かめる
env "${envs[@]}" "$bin"/gateway -config none -web web -host-layout jp -listen "127.0.0.1:$port" -ice-port "$ice_port" -debug >"$tmp/gateway.log" 2>&1 &
pids+=($!)

for _ in $(seq 1 50); do
  curl -fsS -o /dev/null -H "Host: localhost:$port" "http://127.0.0.1:$port/" 2>/dev/null && break
  sleep 0.2
done

# 未認証ではログイン画面だけが配信されること
if ! curl -fsS -H "Host: localhost:$port" "http://127.0.0.1:$port/" | grep -q 'login.js'; then
  echo "未認証で / がログイン画面になっていません" >&2
  cat "$tmp/gateway.log" >&2
  exit 1
fi
code=$(curl -s -o /dev/null -w '%{http_code}' -H "Host: localhost:$port" "http://127.0.0.1:$port/app.js")
[[ $code == 401 ]] || { echo "未認証で app.js が $code になりました" >&2; exit 1; }

# 管理用ソケット経由で登録トークンを発行（gateway enroll）
enroll_out=$(env "${envs[@]}" "$bin"/gateway enroll --admin --label selftest)
echo "$enroll_out"
url=$(grep -o "http://localhost:$port/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out")
url=${url/\#token=/#selftest\&token=}

status=0
# 1. 登録 → ログアウト → ログイン → 映像 → 入力往復 → release_all（#selftest）
# 2. 続けて iPhone 相当のタッチ操作のエミュレーションで、タップ・ドラッグ・文字入力（英字・日本語の確定・
#    code なしの Backspace/Enter）がモックに届いてエコーが返ることを確かめる。ハッシュだけの違いでは
#    再読み込みされないので ?touch を付ける
# 3. Safari で起こりうる挙動（setPointerCapture の例外、タッチの buttons=0）を注入して 2 を繰り返す
#    （Y2_TOUCH_FAULTS で変更でき、空にすると注入なし）
#    続けて日本語入力（入力欄の位置・変換中の文字・ホストの入力ソースを戻したときの知らせ。2026-12-19）
# 4. Chrome を接続したまま待機させ、ゲートウェイに TERM を送って終了処理を確かめる
gw_pid=${pids[1]}
faults=${Y2_TOUCH_FAULTS-capture-throws,buttons-zero}
"$bin"/selftest-cdp -chrome "$chrome" -url "$url" -text-methods ibus,clipboard -ime -touch-url "http://localhost:$port/?touch#selftest-touch" \
  -touch-faults "$faults" -timeout "${secs}s" -linger 10s \
  >"$tmp/cdp.log" 2>&1 &
cdp_pid=$!
tail -n +1 -f "$tmp/cdp.log" --pid "$cdp_pid" &
tail_pid=$!
term_checked=0
mock_ra_before=0
for _ in $(seq 1 $((secs * 5))); do
  if grep -q '^SELFTEST-CDP 確認完了' "$tmp/cdp.log"; then
    echo "--- ゲートウェイに TERM を送ります（Chrome は接続したまま）"
    mock_ra_before=$(grep -c 'release_all を受信' "$tmp/mock.log" || true)
    kill -TERM "$gw_pid"
    for _ in $(seq 1 50); do kill -0 "$gw_pid" 2>/dev/null || break; sleep 0.1; done
    term_checked=1
    break
  fi
  kill -0 "$cdp_pid" 2>/dev/null || break
  sleep 0.2
done
wait "$cdp_pid" || status=$?
wait "$tail_pid" 2>/dev/null || true

# TERM での終了処理：統計・切断・release_all がプロセス終了前に記録されること
if ((status == 0)); then
  if ((term_checked == 0)); then
    echo "TERM の確認に進めませんでした" >&2
    status=1
  elif kill -0 "$gw_pid" 2>/dev/null; then
    echo "TERM から 5 秒たってもゲートウェイが終了しません" >&2
    status=1
  else
    after=$(sed -n '/終了します。接続中のセッションを閉じます/,$p' "$tmp/gateway.log")
    for want in 'セッションの統計' 'release_all を送信' 'クライアント切断' 'セッションを閉じました'; do
      if grep -q "$want" <<<"$after"; then
        echo "  ✔ [TERM] $want"
      else
        echo "  ✘ [TERM] $want が記録されていません" >&2
        status=1
      fi
    done
    grep -E 'release_all を送信' <<<"$after" | sed -E 's/.*(reason=[^ ]+).*/    release_all の理由: \1/'
    if (($(grep -c 'release_all を受信' "$tmp/mock.log" || true) > mock_ra_before)); then
      echo "  ✔ [TERM] モックが（IPC が閉じる前に）release_all を受信"
    else
      echo "  ✘ [TERM] モックが release_all を受信していません" >&2
      status=1
    fi
  fi
fi

if ((status == 0)); then
  # クライアントの例外の名前が control チャネルでゲートウェイに届き、ログに残ること（注入 capture-throws のとき）
  if [[ ,$faults, == *,capture-throws,* ]]; then
    if grep -q 'msg=クライアントの入力処理で例外 .*where=setPointerCapture name=NotFoundError' "$tmp/gateway.log"; then
      echo "  ✔ [例外] setPointerCapture の NotFoundError がゲートウェイのログに残った"
    else
      echo "  ✘ [例外] setPointerCapture の例外がゲートウェイのログにありません" >&2
      status=1
    fi
  fi
  # 文字入力の経路（-debug のときだけ記録される。入力の内容は出ない）
  for want in keydown keyup compositionend beforeinput.insertText beforeinput.deleteContentBackward beforeinput.insertLineBreak; do
    if grep -q "msg=入力の経路 .* src=$want\b" "$tmp/gateway.log"; then
      echo "  ✔ [経路] src=$want が記録された"
    else
      echo "  ✘ [経路] src=$want が記録されていません" >&2
      status=1
    fi
  done
  if grep 'msg=入力の経路' "$tmp/gateway.log" | grep -qE '日本語|かな|KeyZ|abc'; then
    echo "  ✘ [経路] 経路のログに入力の内容が出ています" >&2
    status=1
  fi
  # 切断の理由（2026-12-15 追加）：監査ログの client_connected / client_disconnected が対になり、
  # 「再接続」のボタン・ページの終了（読み込み直し）・ゲートウェイの停止（TERM）の理由が記録されること
  echo "--- 監査ログの接続の記録（開始・終了・理由・接続の時間）"
  python3 - "$tmp/state/y2-remote/audit.log" <<'PY' || status=1
import json, sys
recs = [json.loads(l) for l in open(sys.argv[1])]
conns = {r["conn"]: r for r in recs if r["event"] == "client_connected"}
ends = [r for r in recs if r["event"] == "client_disconnected"]
ok = True
for r in ends:
    print("  %s 開始 %s 終了 %s（%.1f 秒） 理由 %s（ゲートウェイの検出 %s、WebSocket %s、WebRTC %s、ICE %s、接続の理由 %s、最後の出来事 %s）" % (
        r["conn"], r["started"][11:23], r["ended"][11:23], r["duration_s"], r["reason"], r["gateway_reason"] or "なし",
        r.get("ws_close_code", "-"), r["peer_state"] or "-", r["ice_state"] or "-", r.get("connect_reason", "-"), r.get("last_client_event", "-")))
    if r["conn"] not in conns:
        print("  ✘ [理由] 開始の記録がない接続 %s" % r["conn"], file=sys.stderr)
        ok = False
    for k in ("session", "started", "ended", "duration_s", "reason"):
        if k not in r:
            print("  ✘ [理由] %s に %s がありません" % (r["conn"], k), file=sys.stderr)
            ok = False
reasons = {r["reason"] for r in ends}
for want, name in (("client:reconnect", "「再接続」のボタン"), ("client:pagehide", "ページの終了（読み込み直し・移動）"), ("gateway_shutdown", "ゲートウェイの停止")):
    if want in reasons:
        print("  ✔ [理由] %s の切断が %s として記録された" % (name, want))
    else:
        print("  ✘ [理由] %s の切断（%s）が記録されていません: %s" % (name, want, sorted(reasons)), file=sys.stderr)
        ok = False
for bad in ("unknown", "ws_error"):
    if bad in reasons:
        # ws_error：ページの終了の途中で接続し直した（pagehide の後の visibilitychange）などで、すぐに切れた接続
        print("  ✘ [理由] 理由が %s の切断があります" % bad, file=sys.stderr)
        ok = False
# 接続の理由とページの表示の変化（client_event。名前は client_event の name）
names = {r.get("name") for r in recs if r["event"] == "client_event"}
for want in ("connect_initial", "connect_reconnect", "page_hidden", "page_visible"):
    if want in names:
        print("  ✔ [理由] 監査ログに client_event %s" % want)
    else:
        print("  ✘ [理由] 監査ログに client_event %s がありません: %s" % (want, sorted(names)), file=sys.stderr)
        ok = False
sys.exit(0 if ok else 1)
PY
  # 入力の件数（2026-12-18 追加）：切断の行の input（経路別の件数と文字数）の合計が、モックヘルパーが受けた入力と合うこと。
  # 監査ログに入力の中身（確定文字列、キー入力として送る欄の文字）が書かれていないこと
  echo "--- 監査ログの入力の件数（切断の行の input の合計とモックヘルパーの記録の照合）"
  python3 - "$tmp/state/y2-remote/audit.log" "$tmp/mock.log" "$tmp/cdp.log" <<'PY' || status=1
import json, re, sys
raw = open(sys.argv[1]).read()
recs = [json.loads(l) for l in raw.splitlines()]
tot = {}
for r in recs:
    if r["event"] == "client_disconnected":
        for k, v in r.get("input", {}).items():
            tot[k] = tot.get(k, 0) + v
print("  切断の行の合計:", json.dumps(tot, ensure_ascii=False))
ex = max((r for r in recs if r["event"] == "client_disconnected"), key=lambda r: sum(r.get("input", {}).values()), default=None)
if ex:
    print("  切断の行の例:", json.dumps(ex, ensure_ascii=False))
ex = next((r for r in recs if r["event"] == "text_method" and r.get("previous")), None)
if ex:
    print("  切り替えの行の例:", json.dumps(ex, ensure_ascii=False))
mock = open(sys.argv[2]).read().splitlines()
keys_down = sum(1 for l in mock if re.match(r"^KEY \S+ down", l))
texts = {"ibus": [0, 0], "clipboard": [0, 0]}
contents = set()
for l in mock:
    m = re.match(r'^TEXT #\d+ (".*") method=(\w+)$', l)
    if m:
        t = json.loads(m.group(1))
        texts[m.group(2)][0] += 1
        texts[m.group(2)][1] += len(t)
        if len(t) >= 2:
            contents.add(t)
buttons = 0
prev = 0
names = {"left": 1, "right": 2, "middle": 4, "back": 8, "forward": 16}
for l in mock:
    m = re.match(r"^BUTTON #\d+ .* buttons=(.*)$", l)
    if m:
        cur = 0
        for n in re.findall(r"[a-z]+", m.group(1)):
            cur |= names.get(n, 0)
        buttons += bin(cur & ~prev).count("1")
        prev = cur
    elif l.startswith("RELEASE_ALL"):
        prev = 0
wheels = sum(1 for l in mock if l.startswith("WHEEL "))
ok = True
def check(name, got, want):
    global ok
    if got == want:
        print("  ✔ [件数] %s %d" % (name, got))
    else:
        print("  ✘ [件数] %s が合いません: 監査ログ %d、モックヘルパー %d" % (name, got, want), file=sys.stderr)
        ok = False
check("確定文字列（IBus）の件数", tot.get("text_ibus", 0), texts["ibus"][0])
check("確定文字列（IBus）の文字数", tot.get("text_ibus_chars", 0), texts["ibus"][1])
check("確定文字列（クリップボード）の件数", tot.get("text_clipboard", 0), texts["clipboard"][0])
check("確定文字列（クリップボード）の文字数", tot.get("text_clipboard_chars", 0), texts["clipboard"][1])
check("ボタンの押下", tot.get("buttons", 0), buttons)
check("ホイール", tot.get("wheels", 0), wheels)
# キー入力として送る欄：送信の回数（keyfield_sends）だけを残し、文字数とキーの件数は残さない（2026-12-18）。
# 送信の回数は、クライアントの「SELFTEST keyfield ok」の数と合うこと。送るたびに "aB@:_" と Enter（押下 8 回）を送る
sends_ok = sum(1 for l in open(sys.argv[3]) if "SELFTEST keyfield ok" in l)
check("キー入力として送る欄の送信の回数", tot.get("keyfield_sends", 0), sends_ok)
if sends_ok < 1:
    print("  ✘ [件数] キー入力として送る欄の送信がありません", file=sys.stderr)
    ok = False
check("キー入力（キー入力として送る欄を除く押下）", tot.get("keys", 0), keys_down - 8 * sends_ok)
bad_keys = sorted({k for r in recs for k in r.get("input", {}) if k.startswith("keyfield") and k != "keyfield_sends"})
if bad_keys or "keyfield_keys" in raw or "keyfield_chars" in raw:
    print("  ✘ [件数] 監査ログに鍵入力のキーの件数・文字数の欄があります: %s" % bad_keys, file=sys.stderr)
    ok = False
else:
    print("  ✔ [件数] 監査ログに鍵入力のキーの件数・文字数は書かれていない（keyfield_sends だけ）")
if tot.get("text_unknown", 0):
    print("  ✘ [件数] 入れ方の分からない確定文字列があります: %d" % tot["text_unknown"], file=sys.stderr)
    ok = False
leaked = [c for c in contents | {"aB@:_"} if c in raw or json.dumps(c)[1:-1] in raw]
if leaked:
    print("  ✘ [件数] 監査ログに入力の中身が書かれています（%d 件）" % len(leaked), file=sys.stderr)
    ok = False
else:
    print("  ✔ [件数] 監査ログに入力の中身（確定文字列 %d 種類、キー入力として送る欄の文字）は書かれていない" % len(contents))
methods = [r["previous"] + "→" + r["method"] for r in recs if r["event"] == "text_method"]
if "ibus→clipboard" in methods:
    print("  ✔ [件数] 確定文字列の入れ方の切り替えが時刻つきで記録された: %s" % " ".join(methods))
else:
    print("  ✘ [件数] 確定文字列の入れ方の切り替え（ibus→clipboard）が監査ログにありません: %s" % methods, file=sys.stderr)
    ok = False
sys.exit(0 if ok else 1)
PY
fi

echo "--- モックヘルパーの記録（release_all と入力の件数）"
grep -E 'RELEASE_ALL|release_all' "$tmp/mock.log" || true
grep -oE '^(MOTION|BUTTON|WHEEL|KEY|TEXT)' "$tmp/mock.log" | sort | uniq -c || true
echo "--- ゲートウェイの DataChannel の記録（受理と最初のメッセージ。ラベルごとの件数）"
grep -E 'msg="DataChannel' "$tmp/gateway.log" | sed -E 's/.*msg="([^"]+)".* label=([a-z]+).*/\1 \2/' | sort | uniq -c || true
echo "--- 監査ログの出来事"
if [[ -f $tmp/state/y2-remote/audit.log ]]; then
  python3 -c 'import json,sys; [print(json.loads(l)["event"]) for l in open(sys.argv[1])]' "$tmp/state/y2-remote/audit.log" | sort | uniq -c
  python3 -c '
import json, sys
for l in open(sys.argv[1]):
    e = json.loads(l)
    if e["event"] == "dtls_connected":
        print("DTLS フィンガープリント照合: match=%s session=%s remote=%s..." % (e["match"], e["session"], e["remote_fingerprint"][:23]))
' "$tmp/state/y2-remote/audit.log"
  stat -c '監査ログ %a %n' "$tmp/state/y2-remote/audit.log"
  stat -c '資格情報 %a %n' "$tmp/config/y2-remote/credentials/localhost.json"
fi
if ((status != 0)); then
  echo "--- ゲートウェイのログ" >&2
  grep -v 'level=DEBUG' "$tmp/gateway.log" | tail -n 40 >&2
  exit "$status"
fi

# ---- 直接 TLS 構成 ----
# RP ID は全ホスト共通のドメイン、許可 Host はその下のホスト名、Origin は待ち受けポート付き。
# 名前解決は Chrome の --host-resolver-rules、自己署名証明書は公開鍵のハッシュ（--ignore-certificate-errors-spki-list）で受け入れる
echo "=== 直接 TLS 構成"
tls_port=${Y2_SELFTEST_TLS_PORT:-$((port + 10))}
tls_ice=$((tls_port + 1))
rp=rd.y2-selftest.test
host=host1.$rp
t2=$tmp/tls
mkdir -p "$t2/certs"
mkdir -m 700 "$t2/run"
envs2=(XDG_RUNTIME_DIR="$t2/run" XDG_CONFIG_HOME="$t2/config" XDG_STATE_HOME="$t2/state")
spki1=$("$bin"/selftest-cdp gencert -dir "$t2/certs" -name "*.$rp" -serial 1)
# 直接 TLS 構成のモックは「IBus が使えないヘルパー」として、確定文字列の入れ方をクリップボードだけにする
env "${envs2[@]}" "$bin"/mockhelper -text-methods clipboard >"$t2/mock.log" 2>&1 &
pids+=($!)
env "${envs2[@]}" "$bin"/gateway -config none -web web -listen "127.0.0.1:$tls_port" -ice-port "$tls_ice" -rp-id "$rp" -allow-host "$host" \
  -tls-cert "$t2/certs/fullchain.pem" -tls-key "$t2/certs/privkey.pem" >"$t2/gateway.log" 2>&1 &
pids+=($!)
# 指定した公開鍵の証明書が出てくるときだけ成功する（-k で CA の検証は省き、公開鍵を固定して確かめる）
curl_tls() {
  local pin=$1
  shift
  curl -fsS -k --pinnedpubkey "sha256//$pin" --resolve "$host:$tls_port:127.0.0.1" "$@"
}
for _ in $(seq 1 50); do
  curl_tls "$spki1" -o /dev/null "https://$host:$tls_port/" 2>/dev/null && break
  sleep 0.2
done
tls_ok() { echo "  ✔ [TLS] $1"; }
tls_ng() {
  echo "  ✘ [TLS] $1" >&2
  status=1
}
if grep -q "origins=\[https://$host:$tls_port\]" "$t2/gateway.log"; then
  tls_ok "許可 Origin が https://$host:$tls_port（待ち受けポート付き）"
else
  tls_ng "許可 Origin が待ち受けポート付きになっていません"
fi
if curl_tls "$spki1" "https://$host:$tls_port/" | grep -q 'login.js'; then
  tls_ok "未認証ではログイン画面だけ（HTTPS）"
else
  tls_ng "HTTPS でログイン画面を取得できません"
fi
enroll_out=$(env "${envs2[@]}" "$bin"/gateway enroll --admin --label selftest-tls)
url=$(grep -o "https://$host:$tls_port/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out" || true)
if [[ -z $url ]]; then
  tls_ng "登録用 URL が https://$host:$tls_port/ で発行されません: $enroll_out"
else
  url=${url/\#token=/#selftest\&token=}
  "$bin"/selftest-cdp -chrome "$chrome" -url "$url" -text-methods clipboard -timeout "${secs}s" \
    -chrome-arg "--host-resolver-rules=MAP $host 127.0.0.1" -chrome-arg "--ignore-certificate-errors-spki-list=$spki1" ||
    tls_ng "ブラウザでの確認（登録・ログイン・映像・入力往復）に失敗しました"
fi
if [[ -f $t2/state/y2-remote/audit.log ]] && grep -q '"event":"login_success"' "$t2/state/y2-remote/audit.log"; then
  tls_ok "監査ログに login_success（資格情報は RP ID $rp のファイル）"
  stat -c '    資格情報 %a %n' "$t2/config/y2-remote/credentials/$rp.json"
else
  tls_ng "監査ログに login_success がありません"
fi

# 証明書の再読み込み：証明書を更新する仕組みと同じく、鍵 → 証明書の順に rename で置き換える
spki2=$("$bin"/selftest-cdp gencert -dir "$t2/certs" -name "*.$rp" -serial 2 -stage key)
sleep 1.2
if curl_tls "$spki1" -o /dev/null "https://$host:$tls_port/"; then
  tls_ok "鍵だけ置き換わった（組が食い違う）間は、古い証明書を使い続けた"
else
  tls_ng "組が食い違う間に古い証明書が使われていません"
fi
log_has() {
  if grep -q "$1" "$t2/gateway.log"; then tls_ok "$2"; else tls_ng "$2（ログにありません）"; fi
}
log_has '更新された証明書を使えません' "組の食い違いを警告した"
"$bin"/selftest-cdp gencert -dir "$t2/certs" -name "*.$rp" -stage cert
sleep 1.2
if curl_tls "$spki2" -o /dev/null "https://$host:$tls_port/"; then
  tls_ok "証明書も置き換わったら、再起動なしで新しい証明書を使った"
else
  tls_ng "新しい証明書に切り替わっていません"
fi
log_has '証明書を読み直しました' "読み直しを記録した"

if ((status != 0)); then
  echo "--- ゲートウェイのログ（直接 TLS）" >&2
  tail -n 40 "$t2/gateway.log" >&2
fi

# ---- 無操作の切断（2026-12-19） ----
# 時間を短くしたゲートウェイ（-idle-timeout 12s、-idle-warn 5s）で、予告・予告の間の操作による取り消し・切断と、
# 監査ログの切断の理由（idle）を確かめる。入力はポインタの移動だけ
echo "=== 無操作の切断"
idle_port=${Y2_SELFTEST_IDLE_PORT:-$((port + 20))}
t3=$tmp/idle
mkdir -p "$t3"
mkdir -m 700 "$t3/run"
envs3=(XDG_RUNTIME_DIR="$t3/run" XDG_CONFIG_HOME="$t3/config" XDG_STATE_HOME="$t3/state")
env "${envs3[@]}" "$bin"/mockhelper >"$t3/mock.log" 2>&1 &
pids+=($!)
env "${envs3[@]}" "$bin"/gateway -config none -web web -listen "127.0.0.1:$idle_port" -ice-port "$((idle_port + 1))" -idle-timeout 12s -idle-warn 5s \
  >"$t3/gateway.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 50); do
  curl -fsS -o /dev/null -H "Host: localhost:$idle_port" "http://127.0.0.1:$idle_port/" 2>/dev/null && break
  sleep 0.2
done
idle_ok() { echo "  ✔ [無操作] $1"; }
idle_ng() {
  echo "  ✘ [無操作] $1" >&2
  status=1
}
enroll_out=$(env "${envs3[@]}" "$bin"/gateway enroll --admin --label selftest-idle)
url=$(grep -o "http://localhost:$idle_port/enroll#token=[A-Za-z0-9_-]*" <<<"$enroll_out" || true)
if [[ -z $url ]]; then
  idle_ng "登録用 URL が発行されません"
else
  url=${url/\#token=/#selftest\&video\&token=}
  "$bin"/selftest-cdp -chrome "$chrome" -url "$url" -video-only -idle -timeout "${secs}s" || idle_ng "ブラウザでの確認（予告・取り消し・切断）に失敗しました"
fi
if grep -q 'msg=無操作のため切断します' "$t3/gateway.log"; then
  idle_ok "ゲートウェイが無操作で切断した"
else
  idle_ng "ゲートウェイのログに無操作の切断がありません"
fi
python3 - "$t3/state/y2-remote/audit.log" <<'PY' || status=1
import json, sys
recs = [json.loads(l) for l in open(sys.argv[1])]
ends = [r for r in recs if r["event"] == "client_disconnected"]
ok = len(ends) == 1 and ends[0]["reason"] == "idle" and ends[0]["gateway_reason"] == "idle"
for r in ends:
    print("    切断の行: reason=%s gateway_reason=%s 接続の時間 %.1f 秒 input=%s" % (r["reason"], r["gateway_reason"], r["duration_s"], json.dumps(r.get("input"))))
if ok:
    print("  ✔ [無操作] 監査ログの切断の理由が idle")
else:
    print("  ✘ [無操作] 監査ログの切断の理由が idle ではありません", file=sys.stderr)
sys.exit(0 if ok else 1)
PY
if ((status != 0)); then
  echo "--- ゲートウェイのログ（無操作の切断）" >&2
  grep -v 'level=DEBUG' "$t3/gateway.log" | tail -n 30 >&2
fi
exit "$status"
