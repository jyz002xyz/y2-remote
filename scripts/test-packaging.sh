#!/usr/bin/env bash
# パッケージの試験（root は不要。パッケージを入れる試験はしない）。
#   1. 設定ファイルの見本（packaging/*.conf）のキーが、ゲートウェイとヘルパーのフラグとして正しいこと（コメントを外して読ませる）
#   2. make deb で .deb が作れ、中身（ファイル・権限・ユニット・設定ファイル・スクリプト）が設計どおりであること
#   3. nfpm が rpm を作れること（中身の y2-capture は、この配布のライブラリにリンクしたもの。配布用ではない）
# nfpm がなければ 2・3 を飛ばす（go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2）。
#
# 使い方: ./scripts/test-packaging.sh
# shellcheck disable=SC2015 # ok は常に成功するので、A && ok || ng は if と同じ
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
status=0
ok() { echo "  ✔ $1"; }
ng() {
  echo "  ✘ $1" >&2
  status=1
}

echo "=== 1. 設定ファイルの見本"
(cd gateway && CGO_ENABLED=0 go build -o "$work/gateway" ./cmd/gateway)
(cd helper-linux && CGO_ENABLED=0 go build -o "$work/helper-linux" ./cmd/helper-linux)
for name in gateway helper; do
  # コメントの行のうち「#キー = 値」の形のものを外す（同じキーが重なってもよい）
  sed -nE 's/^#([a-z][a-z-]* = .*)$/\1/p' "packaging/$name.conf" >"$work/$name.conf"
  chmod 0600 "$work/$name.conf"
  n=$(wc -l <"$work/$name.conf")
  bin=$work/gateway
  [[ $name == helper ]] && bin=$work/helper-linux
  # 設定ファイルを読んだ後、知らないフラグで止める（読み込みが失敗すれば「起動を拒否しました」が出る）
  out=$("$bin" -config "$work/$name.conf" -no-such-flag 2>&1 || true)
  if [[ $out == *"起動を拒否しました"* ]]; then
    ng "$name.conf の見本：$out"
  elif [[ $out == *"no-such-flag"* ]] && ((n > 0)); then
    ok "$name.conf の見本の $n 行が、正しいキーと値として読める"
  else
    ng "$name.conf の見本を確かめられません：$out"
  fi
done

nfpm=$(command -v nfpm || true)
[[ -n $nfpm ]] || nfpm=$HOME/go/bin/nfpm
if [[ ! -x $nfpm ]]; then
  echo "=== nfpm がないので、パッケージの試験を飛ばします"
  ((status == 0)) && echo "結果: 成功" || echo "結果: 失敗"
  exit "$status"
fi
if ! pkg-config --exists libpipewire-0.3 gstreamer-app-1.0 2>/dev/null; then
  echo "=== y2-capture を作れないので、パッケージの試験を飛ばします"
  ((status == 0)) && echo "結果: 成功" || echo "結果: 失敗"
  exit "$status"
fi

echo "=== 2. .deb"
command make -s deb VERSION=0.0.0~test NFPM="$nfpm" >"$work/make.log" 2>&1 || {
  cat "$work/make.log" >&2
  ng "make deb が失敗しました"
  exit 1
}
deb=$(ls dist/y2-remote_0.0.0~test*_amd64.deb)
ok "作れた：$deb（$(du -h "$deb" | cut -f1)）"
dpkg-deb -c "$deb" >"$work/list"
dpkg-deb -I "$deb" >"$work/info"
mkdir "$work/x"
dpkg-deb -x "$deb" "$work/x"
dpkg-deb -e "$deb" "$work/ctl"

for f in ./usr/bin/y2-remote-gateway ./usr/bin/y2-remotectl ./usr/bin/y2-remote-settings ./usr/libexec/y2-remote/helper-linux \
  ./usr/libexec/y2-remote/y2-capture ./usr/libexec/y2-remote/is-headless-session; do
  grep -qE "^-rwxr-xr-x root/root .* $f$" "$work/list" && ok "$f（0755 root）" || ng "$f がないか権限が違う"
done
for f in ./usr/share/y2-remote/web/index.html ./usr/share/y2-remote/web/app.js ./usr/lib/systemd/user/y2-remote-gateway.service \
  ./usr/lib/systemd/user/y2-remote-helper.service ./etc/y2-remote/gateway.conf ./etc/y2-remote/helper.conf \
  ./usr/share/doc/y2-remote/LICENSE ./usr/share/doc/y2-remote/NOTICE ./usr/share/doc/y2-remote/THIRD_PARTY_LICENSES.md \
  ./usr/share/doc/y2-remote/CONFIGURATION.md ./usr/share/y2-remote/contrib/system/setup-headless-session.sh \
  ./usr/share/y2-remote/contrib/system/README.md ./usr/share/y2-remote/contrib/system/systemd/y2-remote-headless-resume@.service \
  ./usr/share/y2-remote/settings/y2remote_settings/app.py ./usr/share/y2-remote/settings/y2remote_settings/protocol.py \
  ./usr/share/y2-remote/settings/y2remote_settings/model.py ./usr/share/y2-remote/settings/y2remote_settings/__init__.py \
  ./usr/share/applications/io.github.jyz002xyz.Y2RemoteSettings.desktop ./usr/share/doc/y2-remote/SETTINGS.md; do
  grep -qE "^-rw-r--r-- root/root .* $f$" "$work/list" && ok "$f（0644 root）" || ng "$f がないか権限が違う"
done
grep -q 'web/test' "$work/list" && ng "web の試験がパッケージに入っています" || ok "web の試験は入っていない"
# システムの設定を変えるスクリプトは実行できない権限で置く（利用者が bash で選んで実行する）
grep -E 'contrib/system/.*\.sh$' "$work/list" | grep -q '^-rwx' && ng "contrib のスクリプトが実行できる権限です" || ok "contrib のスクリプトは 0644（実行するには bash で明示する）"
# 設定ファイルは conffiles（更新で上書きしない）
for f in /etc/y2-remote/gateway.conf /etc/y2-remote/helper.conf; do
  grep -qx "$f" "$work/ctl/conffiles" && ok "$f は conffiles" || ng "$f が conffiles にない"
done
# ユニットの書き換え
for u in gateway helper; do
  f=$work/x/usr/lib/systemd/user/y2-remote-$u.service
  grep -v '^#' "$f" | grep -q '@' && ng "y2-remote-$u.service に置き換えていない @…@ があります" || ok "y2-remote-$u.service の @…@ はすべて置き換えた"
  grep -q 'RestartPreventExitStatus=2' "$f" && ok "y2-remote-$u.service：設定の誤り（2）でやり直さない" || ng "y2-remote-$u.service に RestartPreventExitStatus=2 がない"
done
grep -qx 'ExecStart=/usr/bin/y2-remote-gateway' "$work/x/usr/lib/systemd/user/y2-remote-gateway.service" && ok "ゲートウェイの ExecStart" || ng "ゲートウェイの ExecStart"
grep -qx 'ExecCondition=/usr/libexec/y2-remote/is-headless-session' "$work/x/usr/lib/systemd/user/y2-remote-helper.service" && ok "ヘルパーの ExecCondition" || ng "ヘルパーの ExecCondition"
# ゲートウェイの既定の web の置き場所
"$work/x/usr/bin/y2-remote-gateway" -h 2>&1 | grep -q '(default "/usr/share/y2-remote/web")' && ok "ゲートウェイの既定の web は /usr/share/y2-remote/web" || ng "ゲートウェイの既定の web"
# 依存関係
grep -q 'Depends:.*libpipewire-0.3-0t64.*gstreamer1.0-pipewire' "$work/info" && ok "Depends に PipeWire と GStreamer" || ng "Depends：$(grep Depends "$work/info")"
grep -q 'Recommends:.*gstreamer1.0-plugins-ugly' "$work/info" && ok "Recommends に x264enc（plugins-ugly）" || ng "Recommends"
grep -q 'Depends:.*python3-gi.*gir1.2-gtk-4.0.*gir1.2-adw-1' "$work/info" && ok "Depends に設定の GUI の python3-gi・GTK4・libadwaita" || ng "Depends に GUI の依存がない"
grep -q 'settings-gui/tests\|tests/test_settings_gui' "$work/list" && ng "GUI の試験がパッケージに入っています" || ok "GUI の試験は入っていない"
# 設定の GUI は、入れた場所（/usr/share/y2-remote/settings）のパッケージを使う（GTK を使わない --list で、ゲートウェイがないと 3）
sed -e "s|/usr/share/y2-remote/settings|$work/x/usr/share/y2-remote/settings|" "$work/x/usr/bin/y2-remote-settings" >"$work/settings-launcher"
set +e
out=$(cd / && PYTHONDONTWRITEBYTECODE=1 XDG_RUNTIME_DIR="$work/norun" python3 "$work/settings-launcher" --list 2>&1); c=$?
set -e
[[ $c == 3 && $out == *"ゲートウェイが動いていません"* ]] && ok "y2-remote-settings は入れた場所のパッケージを読む（ゲートウェイがないと 3）" || ng "y2-remote-settings --list：$c $out"
grep -q '^Exec=y2-remote-settings$' "$work/x/usr/share/applications/io.github.jyz002xyz.Y2RemoteSettings.desktop" && ok ".desktop の Exec" || ng ".desktop の Exec"
if command -v desktop-file-validate >/dev/null; then
  desktop-file-validate "$work/x/usr/share/applications/io.github.jyz002xyz.Y2RemoteSettings.desktop" && ok ".desktop は desktop-file-validate を通る" || ng ".desktop の検証"
fi
"$work/x/usr/bin/y2-remotectl" --help | grep -q 'config set' && ok "y2-remotectl が動く" || ng "y2-remotectl"
# 入れた後の処理はシステムの設定（ヘッドレスセッションなど）を変えず、ユニットも有効にしない
grep -v '^ *#' "$work/ctl/postinst" | grep -qE 'systemctl|enable|logind|gdm|loginctl' && ng "postinst がシステムの設定を変えています" || ok "postinst はグループと証明書の置き場所を作るだけ"
# y2-capture のライブラリ
ldd "$work/x/usr/libexec/y2-remote/y2-capture" | grep -q 'not found' && ng "y2-capture のライブラリが見つからない" || ok "y2-capture のライブラリはすべて見つかる"

echo "=== 3. .rpm（配布用ではない。作れることだけを確かめる）"
if command make -s rpm VERSION=0.0.0~test NFPM="$nfpm" >"$work/rpm.log" 2>&1; then
  rpm=$(ls dist/y2-remote-0.0.0~test*.rpm)
  ok "作れた：$rpm（$(du -h "$rpm" | cut -f1)）"
  rm -f "$rpm"
else
  ng "make rpm が失敗しました：$(tail -3 "$work/rpm.log")"
fi
rm -f "$deb"

((status == 0)) && echo "結果: 成功" || echo "結果: 失敗"
exit "$status"
