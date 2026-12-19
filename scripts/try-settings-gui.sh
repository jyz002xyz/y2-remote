#!/usr/bin/env bash
# 設定の GUI（y2-remote-settings）と CLI（y2-remotectl）を、一時のゲートウェイで試す（docs/SETTINGS.md）。
#
# 引数なしで実行すると、次を順に行う。
#   1. 一時のディレクトリを作る（XDG_RUNTIME_DIR・XDG_CONFIG_HOME・XDG_STATE_HOME をその中にする）
#   2. 一時のゲートウェイを起動する（ループバックだけ。ポートは既定 18800 と 18801。設定ファイルも一時のもの）
#   3. CLI を試すためのコマンドを表示し、GUI を起動する
# GUI を閉じるか Ctrl+C を押すと、一時のゲートウェイを止め、一時のディレクトリを消す。
# 常駐のゲートウェイの管理用ソケット・設定ファイル・状態・資格情報には触れない（起動の前にパスを比べて確かめる）。
#
# 使い方: ./scripts/try-settings-gui.sh [--no-gui]
#   --no-gui   GUI の起動の直前まで行い、CLI で状態を 1 回読んでから片付けて終わる（画面のない環境での試験用）
# 環境変数: Y2_TRY_PORT（待ち受けのポート。既定 18800。ICE はその次）、Y2_TRY_TRIAL（確定待ちの時間。既定 2m）
#           試験用：Y2_TRY_HOLD=1（--no-gui のとき Ctrl+C まで待つ）、Y2_TRY_SELFTEST_COLLIDE=1（パスの確かめで止まることの確認）
set -euo pipefail
cd "$(dirname "$0")/.."
repo=$(pwd)

no_gui=0
case "${1:-}" in
  "") ;;
  --no-gui) no_gui=1 ;;
  -h | --help)
    sed -n '2,16p' "$0" | sed 's/^# \{0,1\}//'
    exit 0
    ;;
  *)
    echo "使い方: $0 [--no-gui]" >&2
    exit 2
    ;;
esac
port=${Y2_TRY_PORT:-18800}
ice=$((port + 1))
trial=${Y2_TRY_TRIAL:-2m}
if ! [[ $port =~ ^[0-9]+$ ]] || ((port < 1024 || port > 65534)); then
  echo "Y2_TRY_PORT は 1024〜65534 にしてください（$port）" >&2
  exit 2
fi

# ---- 常駐のゲートウェイのパス（今の環境変数から。比べるためだけに使い、開かない） ----
real_runtime=${XDG_RUNTIME_DIR:-}
real_config=${XDG_CONFIG_HOME:-$HOME/.config}
real_state=${XDG_STATE_HOME:-$HOME/.local/state}
if [[ -n $real_runtime ]]; then
  real_admin=$real_runtime/y2-remote/admin.sock
  real_helper=$real_runtime/y2-remote/helper.sock
else
  real_admin=$HOME/.y2-remote/admin.sock
  real_helper=$HOME/.y2-remote/helper.sock
fi
real_paths=("$real_admin" "$real_helper" "$real_config/y2-remote" "$real_state/y2-remote" /etc/y2-remote)

# ---- 一時のディレクトリ ----
tmp=$(mktemp -d "${TMPDIR:-/tmp}/y2-try-settings.XXXXXX")
gw_pid=
# shellcheck disable=SC2329 # trap から呼ばれる
cleanup() {
  trap - EXIT INT TERM
  if [[ -n $gw_pid ]] && kill -0 "$gw_pid" 2>/dev/null; then
    kill "$gw_pid" 2>/dev/null || true
    for _ in $(seq 1 50); do kill -0 "$gw_pid" 2>/dev/null || break; sleep 0.1; done
    kill -KILL "$gw_pid" 2>/dev/null || true
  fi
  wait 2>/dev/null || true
  # 消すのは、このスクリプトが作った一時のディレクトリだけ
  if [[ $tmp == "${TMPDIR:-/tmp}"/y2-try-settings.* && -d $tmp ]]; then
    rm -rf -- "$tmp"
  fi
  echo "一時のゲートウェイを止め、一時のディレクトリを消しました。"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

mkdir -m 700 "$tmp/run" "$tmp/config" "$tmp/state" "$tmp/bin"
mkdir -m 700 "$tmp/config/y2-remote"
conf=$tmp/config/y2-remote/gateway.conf
admin_sock=$tmp/run/y2-remote/admin.sock
helper_sock=$tmp/run/y2-remote/helper.sock
if [[ ${Y2_TRY_SELFTEST_COLLIDE:-} == 1 ]]; then
  # 試験用：一時の管理用ソケットを常駐のものと同じにして、下の確かめで止まることを確かめる
  admin_sock=$real_admin
fi
try_paths=("$admin_sock" "$helper_sock" "$conf" "$tmp/state/y2-remote" "$tmp/config/y2-remote/credentials")

# ---- 常駐のものに触れないことを確かめる ----
abs() { realpath -m -- "$1"; }
for t in "${try_paths[@]}"; do
  ta=$(abs "$t")
  case $ta in
    "$(abs "$tmp")"/*) ;;
    *)
      echo "中止: 一時のパス $ta が一時のディレクトリの外です" >&2
      exit 1
      ;;
  esac
  for r in "${real_paths[@]}"; do
    ra=$(abs "$r")
    if [[ $ta == "$ra" || $ta == "$ra"/* || $ra == "$ta"/* ]]; then
      echo "中止: 一時のパス $ta が常駐のゲートウェイのパス $ra と重なります" >&2
      exit 1
    fi
  done
done
# ポートが空いているか（常駐のゲートウェイや、ほかのプログラムと重ならない）
for p in "$port" "$ice"; do
  if (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then
    echo "中止: ポート $p はほかのプログラムが使っています（Y2_TRY_PORT で変えてください）" >&2
    exit 1
  fi
done

# ---- ビルド ----
echo "ゲートウェイと y2-remotectl をビルドしています…"
(cd gateway && CGO_ENABLED=0 go build -o "$tmp/bin/gateway" ./cmd/gateway && CGO_ENABLED=0 go build -o "$tmp/bin/y2-remotectl" ./cmd/y2-remotectl)

envs=(XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config" XDG_STATE_HOME="$tmp/state")
# CLI のラッパー（一時の環境と管理用ソケットを必ず使う）
cat >"$tmp/bin/ctl" <<WRAP
#!/usr/bin/env bash
exec env ${envs[*]@Q} ${tmp@Q}/bin/y2-remotectl --admin-socket ${admin_sock@Q} "\$@"
WRAP
cat >"$tmp/bin/enroll" <<WRAP
#!/usr/bin/env bash
exec env ${envs[*]@Q} ${tmp@Q}/bin/gateway enroll --admin-socket ${admin_sock@Q} "\$@"
WRAP
chmod 700 "$tmp/bin/ctl" "$tmp/bin/enroll"

printf '# 試験用の設定ファイル（scripts/try-settings-gui.sh。終わると消える）\nlisten = 127.0.0.1:%d\nice-port = %d\n' "$port" "$ice" >"$conf"
chmod 600 "$conf"

# ---- 一時のゲートウェイ ----
env "${envs[@]}" "$tmp/bin/gateway" -config "$conf" -web "$repo/web" -socket "$helper_sock" -admin-socket "$admin_sock" \
  -settings-trial "$trial" >"$tmp/gateway.log" 2>&1 &
gw_pid=$!
for _ in $(seq 1 100); do
  [[ -S $admin_sock ]] && curl -fsS -o /dev/null -m 1 -H "Host: localhost:$port" "http://127.0.0.1:$port/" 2>/dev/null && break
  kill -0 "$gw_pid" 2>/dev/null || break
  sleep 0.1
done
if ! "$tmp/bin/ctl" status >/dev/null 2>&1; then
  echo "一時のゲートウェイが起動しません。ログ:" >&2
  tail -n 20 "$tmp/gateway.log" >&2
  exit 1
fi

cat <<EOF

一時のゲートウェイを起動しました（PID $gw_pid、http://localhost:$port/、ループバックだけ）。
  一時のディレクトリ: $tmp
  設定ファイル:       $conf
  管理用ソケット:     $admin_sock
  ログ:               $tmp/gateway.log
常駐のゲートウェイには触れません。GUI を閉じるか Ctrl+C を押すと、片付けて終わります。

CLI を試すには、別の端末で次を実行してください（一時のゲートウェイにつながります）:
  $tmp/bin/ctl status
  $tmp/bin/ctl config list
  $tmp/bin/ctl config set idle-timeout=10m
  $tmp/bin/ctl config set ice-port=$((port + 2))     # 再起動が要る（確認が出る）
  $tmp/bin/ctl config confirm                        # または config revert
  tail -f $tmp/gateway.log
ブラウザで確定待ちの帯を試すときは、$tmp/bin/enroll --admin で登録用 URL を出して開いてください。
EOF

if ((no_gui)); then
  echo
  echo "--no-gui: GUI の起動の直前で止めます。CLI で状態を読みます:"
  "$tmp/bin/ctl" status
  if [[ ${Y2_TRY_HOLD:-} == 1 ]]; then
    # 試験用：Ctrl+C（SIGINT）か SIGTERM まで待ち、片付けを確かめられるようにする
    echo "Y2_TRY_HOLD: Ctrl+C を待ちます"
    wait "$gw_pid" || true
  fi
  exit 0
fi

# ---- GUI ----
if ! /usr/bin/python3 -c 'import gi; gi.require_version("Gtk", "4.0"); gi.require_version("Adw", "1")' 2>/dev/null; then
  echo "GTK4 と libadwaita の Python バインディングがありません（Ubuntu: python3-gi gir1.2-gtk-4.0 gir1.2-adw-1）。" >&2
  exit 1
fi
if [[ -z ${WAYLAND_DISPLAY:-} && -z ${DISPLAY:-} ]]; then
  echo "画面（WAYLAND_DISPLAY・DISPLAY）がないので GUI を開けません。デスクトップの端末で実行してください（CLI は上のコマンドで試せます）。" >&2
  exit 1
fi
echo
echo "GUI を起動します…"
set +e
# GUI は元の環境のまま起動する（XDG_RUNTIME_DIR を変えると、Wayland のソケット wayland-0 が見つからない）。
# GUI が話すのは --admin-socket の一時の管理用ソケットだけ（既定のソケットは使わない。y2remote_settings/protocol.py）
PYTHONDONTWRITEBYTECODE=1 /usr/bin/python3 "$repo/settings-gui/y2-remote-settings" --admin-socket "$admin_sock"
set -e
