#!/usr/bin/env bash
# ソースから使うときに、常駐用のユーザーユニット（deploy/systemd-user/）を配置・有効化する。**ユーザーの権限で実行する**
# （sudo は不要）。何度実行してもよい（冪等）。パッケージで入れたときは使わない（ユニットは /usr/lib/systemd/user/ にある）。
#
#   ./scripts/install-user-units.sh              配置して有効化する
#   ./scripts/install-user-units.sh --uninstall  止めて無効化し、配置したファイルを消す（元に戻す）
#
# 配置・有効化するもの（~/.config/systemd/user/。@…@ はこのリポジトリの bin/ などの絶対パスに置き換える）
#   - y2-remote-gateway.service：常に動かす（default.target。Linger が有効なら起動時から）。設定は設定ファイル
#   - y2-remote-helper.service：graphical-session.target とともに起動・停止。ExecCondition で
#     席のないセッション（ヘッドレス）のときだけ動く。seat0 のローカルのセッションでは起動しない
# bin/gateway と bin/helper-linux もここでビルドする。
set -euo pipefail
cd "$(dirname "$0")/.."
repo=$(pwd)
dir=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
units=(y2-remote-gateway.service y2-remote-helper.service)

if ((EUID == 0)); then
  echo "ユーザーの権限で実行してください（sudo は不要）" >&2
  exit 1
fi

if [[ ${1:-} == --uninstall ]]; then
  for u in "${units[@]}"; do
    if [[ -f $dir/$u ]]; then
      systemctl --user disable --now "$u" 2>/dev/null || true
      rm -f "$dir/$u"
      echo "止めて無効化し、消しました：$u"
    else
      echo "変更なし：$u はない"
    fi
  done
  systemctl --user daemon-reload
  systemctl --user reset-failed "${units[@]}" 2>/dev/null || true
  exit 0
elif [[ -n ${1:-} ]]; then
  echo "使い方: $0 [--uninstall]" >&2
  exit 2
fi

if [[ $(loginctl show-user "$(id -un)" -p Linger --value 2>/dev/null) != yes ]]; then
  echo "注意：Linger が有効ではないため、ゲートウェイはこのユーザーがログインしている間だけ動きます" >&2
fi
mkdir -p bin "$dir"
CGO_ENABLED=0 go build -o bin/gateway ./gateway/cmd/gateway
CGO_ENABLED=0 go build -o bin/helper-linux ./helper-linux/cmd/helper-linux
# y2-capture（カーソルを手元で描く経路。capture/）。作れなければ置かない（helper はカーソルを映像に描き込む方式で動く）
if pkg-config --exists libpipewire-0.3 gstreamer-app-1.0 gstreamer-allocators-1.0 gstreamer-video-1.0 2>/dev/null; then
  command make -s -C capture out/y2-capture
  install -m 0755 capture/out/y2-capture bin/y2-capture.new && mv -f bin/y2-capture.new bin/y2-capture
  echo "作りました：bin/y2-capture"
else
  rm -f bin/y2-capture
  echo "注意：y2-capture のビルドに要るパッケージがありません（README の「ソースから作る」）。カーソルは映像に描き込みます" >&2
fi

changed=0
for u in "${units[@]}"; do
  sed -e "s|@WORKDIR@|$repo|g" -e "s|@GATEWAY@|$repo/bin/gateway -web $repo/web|g" \
    -e "s|@HELPER@|$repo/bin/helper-linux|g" -e "s|@IS_HEADLESS@|$repo/scripts/is-headless-session.sh|g" \
    "deploy/systemd-user/$u" >"$dir/.$u.tmp"
  if [[ -f $dir/$u ]] && cmp -s "$dir/.$u.tmp" "$dir/$u"; then
    rm -f "$dir/.$u.tmp"
    echo "変更なし：$dir/$u"
  else
    mv "$dir/.$u.tmp" "$dir/$u"
    echo "置きました：$dir/$u"
    changed=1
  fi
done
((changed)) && systemctl --user daemon-reload

systemctl --user enable y2-remote-gateway.service y2-remote-helper.service
# ゲートウェイはすぐに動かす（変更があれば再起動）。helper-linux はグラフィカルなセッションに任せる
if ((changed)); then
  systemctl --user restart y2-remote-gateway.service
else
  systemctl --user start y2-remote-gateway.service
fi
if systemctl --user is-active --quiet graphical-session.target; then
  # 既にヘッドレスセッションの中なら、いま起動する（seat0 なら ExecCondition で起動しない）
  systemctl --user start y2-remote-helper.service || true
fi
echo
systemctl --user --no-pager --lines=3 status "${units[@]}" || true
