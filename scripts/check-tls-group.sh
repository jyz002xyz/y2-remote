#!/usr/bin/env bash
# y2-remote-tls グループに入れて再ログイン（または再起動）した後に、sg を使わずにゲートウェイが証明書を読めるかを確かめる（sudo 不要）。
#
# 使い方:
#   ./scripts/check-tls-group.sh
#
# 直接 TLS 構成のゲートウェイを、別ポート（既定 18473/18474）・一時ディレクトリ（資格情報・監査ログ・ソケット）で
# 一時的に起動し、次を確かめてすぐ停止する。実際の資格情報や監査ログには触れない。モックは起動しない。
#   1. ゲートウェイのプロセスの /proc/<pid>/status の Groups（補助グループ）に y2-remote-tls の GID があること
#      （sg で起動した場合は主グループ（Gid の実効 GID）になるので、それも受け付けて「sg 経由」と表示する）
#   2. ログに「TLS の証明書を読みました」が出て、待ち受けを始めたこと
#   3. このマシンから curl（-k なし）で接続し、証明書の検証が通って 200 が返ること
# 結果は「OK」または「NG と理由」で表示し、NG なら終了コード 1 を返す。
# 指定: Y2_RP_ID（必須。証明書のドメイン、例 rd.example.net）、Y2_DIRECT_HOST、Y2_SERVE_IP、Y2_CHECK_PORT、Y2_CHECK_ICE_PORT
set -euo pipefail
cd "$(dirname "$0")/.."

group=y2-remote-tls
rp=${Y2_RP_ID:-}
[[ -n $rp ]] || { echo "Y2_RP_ID（証明書のドメイン。例 rd.example.net）を指定してください" >&2; exit 2; }
host=${Y2_DIRECT_HOST:-$(hostname -s | tr '[:upper:]' '[:lower:]').$rp}
ip=${Y2_SERVE_IP:-$(tailscale ip -4 2>/dev/null | head -n 1 || true)}
port=${Y2_CHECK_PORT:-18473}
iceport=${Y2_CHECK_ICE_PORT:-18474}

ng=()
fail() {
  echo "NG"
  printf '  - %s\n' "$@"
  exit 1
}

gid=$(getent group "$group" | cut -d: -f3 || true)
[[ -n $gid ]] || fail "グループ $group がありません（docs/CONFIGURATION.md の TLS の手順を確認してください）"
[[ -n $ip ]] || fail "Tailscale の IP を取得できません（Y2_SERVE_IP で指定できます）"

# このシェル自身がグループを持っているか（持っていなければ、子のゲートウェイも持たない）
shell_has=no
for g in $(id -G); do
  [[ $g == "$gid" ]] && shell_has=yes
done

tmp=$(mktemp -d)
pid=
# shellcheck disable=SC2329 # trap から呼ばれる
cleanup() {
  if [[ -n $pid ]] && kill -0 "$pid" 2>/dev/null; then
    kill -TERM "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  rm -rf "$tmp"
}
trap cleanup EXIT INT TERM

CGO_ENABLED=0 go build -o "$tmp/gateway" ./gateway/cmd/gateway

# 起動済みのゲートウェイと重ならないよう、ポート・ソケット・資格情報・監査ログはすべて別にする
"$tmp/gateway" -config none -web web -listen "$ip:$port" -ice-ip "$ip" -ice-port "$iceport" \
  -rp-id "$rp" -allow-host "$host" \
  -cred-dir "$tmp/credentials" -audit-log "$tmp/audit.log" \
  -admin-socket "$tmp/admin.sock" -socket "$tmp/helper.sock" \
  >"$tmp/gateway.log" 2>&1 &
pid=$!

# 待ち受けの開始か、プロセスの終了（起動の拒否）を待つ（最大 15 秒）
started=no
for _ in $(seq 1 60); do
  if grep -q 'msg=待ち受け開始 listen=' "$tmp/gateway.log"; then
    started=yes
    break
  fi
  kill -0 "$pid" 2>/dev/null || break
  sleep 0.25
done

# 1. プロセスのグループ
proc_groups=
how=
if kill -0 "$pid" 2>/dev/null; then
  proc_groups=$(awk '/^Groups:/ { $1 = ""; sub(/^ /, ""); print }' "/proc/$pid/status")
  proc_egid=$(awk '/^Gid:/ { print $3 }' "/proc/$pid/status")
  for g in $proc_groups; do
    [[ $g == "$gid" ]] && how="Groups（補助グループ）にある。sg なしで有効"
  done
  if [[ -z $how && $proc_egid == "$gid" ]]; then
    how="主グループ（実効 GID）として有効。sg 経由の起動で、Groups にはない（再起動後の確認としては sg なしで実行すること）"
  fi
  if [[ -z $how ]]; then
    ng+=("ゲートウェイのプロセスの Groups に $gid（$group）がありません（Groups: ${proc_groups:-なし}、実効 GID: $proc_egid）")
  fi
else
  ng+=("ゲートウェイが起動直後に終了しました（下のログを参照）")
fi
if [[ $shell_has != yes ]]; then
  ng+=("このシェルの所属グループ（id -G）に $gid（$group）がありません。再起動前、またはログインし直していない可能性があります（一時的には sg $group -c で起動できます）")
fi

# 2. 証明書の読み込みと待ち受け
if grep -q 'msg="TLS の証明書を読みました"' "$tmp/gateway.log"; then
  cert_line=$(grep 'msg="TLS の証明書を読みました"' "$tmp/gateway.log" | grep -oE 'names=[^ ]+ not_after="[^"]*"' || true)
else
  ng+=("ログに「TLS の証明書を読みました」がありません")
fi
[[ $started == yes ]] || ng+=("待ち受けを開始していません")

# 3. 証明書の検証つきの接続（名前は Tailscale の IP に向ける。DNS の確認は getent ahosts で別に行う）
http=
if [[ $started == yes ]]; then
  http=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
    --resolve "$host:$port:$ip" "https://$host:$port/" 2>"$tmp/curl.err" || true)
  [[ $http == 200 ]] || ng+=("curl（-k なし）で https://$host:$port/ が 200 になりません（HTTP ${http:-なし}: $(tr '\n' ' ' <"$tmp/curl.err")）")
fi

# 停止して、待ち受けが残っていないことを確かめる
kill -TERM "$pid" 2>/dev/null || true
wait "$pid" 2>/dev/null || true
pid=
if ss -ltn 2>/dev/null | grep -q "$ip:$port "; then
  ng+=("停止後も $ip:$port の待ち受けが残っています")
fi

if ((${#ng[@]} == 0)); then
  echo "OK"
  echo "  - ゲートウェイのプロセスで $gid（$group）が有効：$how"
  echo "  - 証明書を読めた（${cert_line:-}）"
  echo "  - curl（-k なし）で https://$host:$port/ に 200。停止後に待ち受けは残っていない"
  exit 0
fi
echo "NG"
printf '  - %s\n' "${ng[@]}"
echo "  ゲートウェイのログ:"
sed 's/^/    /' "$tmp/gateway.log"
exit 1
