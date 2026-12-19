#!/usr/bin/env bash
# モックヘルパーとゲートウェイをビルドして起動する（開発用）。Ctrl-C で両方とも終了する。
#
# 使い方:
#   ./scripts/run-dev.sh [ゲートウェイへの追加引数...]
#       ローカル構成。http://localhost:8443/ で開く（RP ID は localhost）
#   ./scripts/run-dev.sh --serve [ゲートウェイへの追加引数...]
#       serve 構成。待ち受けは 127.0.0.1:8443 のまま、TLS は tailscale serve が終端し、
#       ICE はこのマシンの Tailscale アドレスで受ける。RP ID と -allow-host は MagicDNS 名。
#       ゲートウェイとヘルパーは 60 分で自動停止する（tailscale serve は別に起動する。docs/CONFIGURATION.md）
#       名前と IP は tailscale から取得する（Y2_SERVE_HOST / Y2_SERVE_IP で上書き可）
#   ./scripts/run-dev.sh --direct [ゲートウェイへの追加引数...]
#       直接 TLS 構成（フェーズ1b）。ゲートウェイが Tailscale のアドレス:8443 で TLS 待ち受けし、ICE も同じアドレスで受ける。
#       RP ID は Y2_RP_ID（必須。例 rd.example.net）、許可 Host は <ホスト名>.<RP ID>（Origin は https://<名前>:8443）。
#       証明書は既定の /etc/y2-remote/tls/{fullchain,privkey}.pem（別の仕組みで発行・更新し、ゲートウェイは読むだけ）。
#       別の証明書を使う場合は -tls-cert / -tls-key を追加引数で渡す。ゲートウェイとヘルパーは 60 分で自動停止する
#       （Y2_RP_ID / Y2_DIRECT_HOST / Y2_SERVE_IP / Y2_DIRECT_PORT で上書き可）
#   --helper-linux（上の構成と組み合わせる。例 ./scripts/run-dev.sh --direct --helper-linux -debug）
#       モックの代わりに helper-linux（フェーズ2a）を使い、このユーザーの GNOME のデスクトップを実際に共有・操作する。
#       画面共有の間は GNOME の上部バーに表示が出る。helper-linux への追加の引数は Y2_HELPER_ARGS で渡す
#       （例 Y2_HELPER_ARGS="-max-width 1280 -debug"）。SSH から起動しても、同じユーザーのセッションバスに接続して動く
set -euo pipefail
cd "$(dirname "$0")/.."

mode=local
helper=mock
while (($# > 0)); do
  case $1 in
    --serve) mode=serve ;;
    --direct) mode=direct ;;
    --helper-linux) helper=linux ;;
    *) break ;;
  esac
  shift
done

mkdir -p bin
# 常駐のゲートウェイ（フェーズ2b、y2-remote-gateway.service）が動いていれば止めない。同じポートで待ち受けられず、
# しかも常駐のゲートウェイが、ここで起動するヘルパー（既定のソケット）に接続して、seat0 のデスクトップを
# 遠隔から操作できる状態になるため（seat0 の共有は機械の前での開発と試験に限る。2026-12-15 決定）
if systemctl --user is-active --quiet y2-remote-gateway.service 2>/dev/null; then
  echo "常駐のゲートウェイ（y2-remote-gateway.service）が動いています。先に止めてください：" >&2
  echo "  systemctl --user stop y2-remote-gateway.service（終わったら start で戻す）" >&2
  exit 1
fi
CGO_ENABLED=0 go build -o bin/gateway ./gateway/cmd/gateway
if [[ $helper == linux ]]; then
  CGO_ENABLED=0 go build -o bin/helper-linux ./helper-linux/cmd/helper-linux
  # shellcheck disable=SC2206 # 空白で区切った追加の引数を、そのまま渡す
  helper_cmd=(./bin/helper-linux -config none ${Y2_HELPER_ARGS:-})
else
  CGO_ENABLED=0 go build -o bin/mockhelper ./mockhelper
  helper_cmd=(./bin/mockhelper)
fi

args=()
stop=()
if [[ $mode == serve ]]; then
  host=${Y2_SERVE_HOST:-$(tailscale status --json | python3 -c 'import json,sys; print(json.load(sys.stdin)["Self"]["DNSName"].rstrip("."))')}
  ip=${Y2_SERVE_IP:-$(tailscale ip -4 | head -n 1)}
  if [[ -z $host || -z $ip ]]; then
    echo "Tailscale の MagicDNS 名または IP を取得できません（Y2_SERVE_HOST / Y2_SERVE_IP で指定できます）" >&2
    exit 1
  fi
  args=(-allow-host "$host" -ice-ip "$ip" -rp-id "$host")
  stop=(timeout --signal=TERM --kill-after=10s 60m)
elif [[ $mode == direct ]]; then
  rp=${Y2_RP_ID:-}
  if [[ -z $rp ]]; then
    echo "直接 TLS 構成では Y2_RP_ID（証明書のドメイン。例 rd.example.net）を指定してください" >&2
    exit 1
  fi
  host=${Y2_DIRECT_HOST:-$(hostname -s | tr '[:upper:]' '[:lower:]').$rp}
  ip=${Y2_SERVE_IP:-$(tailscale ip -4 | head -n 1)}
  dport=${Y2_DIRECT_PORT:-8443}
  if [[ -z $ip ]]; then
    echo "Tailscale の IP を取得できません（Y2_SERVE_IP で指定できます）" >&2
    exit 1
  fi
  args=(-listen "$ip:$dport" -ice-ip "$ip" -rp-id "$rp" -allow-host "$host")
  stop=(timeout --signal=TERM --kill-after=10s 60m)
fi

# どちらもバックグラウンドで起動し、Ctrl-C（INT）・TERM・終了時に明示的に止める
# （timeout は自分のプロセスグループを作るため、端末の Ctrl-C が子に届かない）
# 止める順は起動の逆（ゲートウェイ → モック）。ゲートウェイの終了処理（切断時の release_all など）が
# 終わるのを待ってからモックを止める。同時に止めると、モックが先に終わり、ゲートウェイが接続のリセットを記録するため
pids=()
# shellcheck disable=SC2329 # trap から呼ばれる
stop_all() {
  trap - EXIT INT TERM
  local i
  for ((i = ${#pids[@]} - 1; i >= 0; i--)); do
    kill "${pids[i]}" 2>/dev/null || true
    wait "${pids[i]}" 2>/dev/null || true
  done
}
trap stop_all EXIT INT TERM

"${stop[@]}" "${helper_cmd[@]}" &
pids+=($!)
if [[ $helper == linux ]]; then
  echo "ヘルパーは helper-linux です。ゲートウェイの接続中は、このユーザーの GNOME のデスクトップを共有します（上部バーに表示が出ます）"
fi

if [[ $mode == serve ]]; then
  echo "serve 構成で起動します（$(date -d '+60 minutes' '+%H:%M:%S') に自動停止）"
  echo "  1. 別の端末で tailscale serve を起動（https://$host/ → http://127.0.0.1:8443。docs/CONFIGURATION.md）"
  echo "  2. 登録用 URL を発行: ./bin/gateway enroll --admin --label phone"
  echo "  3. iPhone で表示された https://$host/enroll#token=... を開いてパスキーを登録"
elif [[ $mode == direct ]]; then
  echo "直接 TLS 構成で起動します（$(date -d '+60 minutes' '+%H:%M:%S') に自動停止。RP ID $rp）"
  echo "  1. 初回は登録用 URL を発行: ./bin/gateway enroll --admin --label 名前（パスキーごとに別に発行）"
  echo "  2. iPhone などで https://$host:$dport/ を開く（登録は表示された https://$host:$dport/enroll#token=...）"
  echo "  証明書を読めずに起動を拒否した場合は、表示された理由（y2-remote-tls グループへの所属など）を確認してください"
else
  echo "ブラウザで http://localhost:8443/ を開いてください（WebAuthn のため 127.0.0.1 ではなく localhost）"
  echo "  初回は別の端末で ./bin/gateway enroll --admin --label 名前 を実行し、表示された URL を開いて登録"
fi
"${stop[@]}" ./bin/gateway -config none -web web "${args[@]}" "$@" &
pids+=($!)
wait "${pids[1]}" || true
