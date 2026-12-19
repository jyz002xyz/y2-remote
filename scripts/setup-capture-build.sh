#!/usr/bin/env bash
# y2-capture（取得と映像の前段を受け持つ C のプログラム。2026-12-15 決定の方式 (d)）の試作とビルドに必要な
# パッケージを Ubuntu に導入する。**root で実行する**（sudo ./scripts/setup-capture-build.sh [--fuzz]）。
# 何度実行しても同じ結果になる（冪等）。導入済みのものは入れ直さない。apt だけを使い、外部のリポジトリは追加しない。
# システムの設定（gdm、gnome-remote-desktop、ufw、グループなど）は変更しない。パッケージの導入だけを行う。
#
# 導入するもの:
#   libpipewire-0.3-dev              : libpipewire の C の API（pw_stream など）。libspa-0.2-dev（SPA の POD・メタデータの定義）も入る
#   libspa-0.2-dev                   : 明示（上の依存で入るが、直接使うので名前を挙げる）
#   libgstreamer1.0-dev              : GStreamer の C の API（gst_parse_launch など）
#   libgstreamer-plugins-base1.0-dev : appsrc（gstreamer-app-1.0）と映像の情報（gstreamer-video-1.0）
#   gcc、make、pkg-config            : 導入済み（確かめるだけ）。AddressSanitizer・UndefinedBehaviorSanitizer の
#                                      実行時ライブラリ（libasan8・libubsan1）は gcc の依存で導入済み
#   --fuzz を付けたとき: clang と libclang-rt-dev（libFuzzer とサニタイザの実行時ライブラリ。clang だけでは
#                        --no-install-recommends のためリンクできない。2026-12-15 の実行で判明）
#
# 元に戻す方法: sudo apt-get remove <上のパッケージ>（ほかに使うものがなければ sudo apt-get autoremove）
set -euo pipefail

if [[ ${EUID} -ne 0 ]]; then
  echo "このスクリプトは root 権限が必要です: sudo $0 ${*:-}" >&2
  exit 1
fi

PACKAGES=(libpipewire-0.3-dev libspa-0.2-dev libgstreamer1.0-dev libgstreamer-plugins-base1.0-dev gcc make pkg-config)
case ${1:-} in
  --fuzz) PACKAGES+=(clang libclang-rt-dev) ;;
  '') ;;
  *)
    echo "使い方: sudo $0 [--fuzz]" >&2
    exit 2
    ;;
esac

installed() { dpkg-query -W -f='${Status}' "$1" 2>/dev/null | grep -q "install ok installed"; }

missing=()
for p in "${PACKAGES[@]}"; do
  installed "$p" || missing+=("$p")
done

if ((${#missing[@]} == 0)); then
  echo "変更なし：必要なパッケージはすべて導入済みです（${PACKAGES[*]}）"
else
  echo "導入します: ${missing[*]}"
  apt-get update
  apt-get install -y --no-install-recommends "${missing[@]}"
fi

echo
echo "== 確認（pkg-config で見つかるか）"
fail=0
for m in libpipewire-0.3 libspa-0.2 gstreamer-1.0 gstreamer-app-1.0 gstreamer-video-1.0; do
  if v=$(pkg-config --modversion "$m" 2>/dev/null); then
    echo "  ✔ $m $v"
  else
    echo "  ✘ $m が見つかりません" >&2
    fail=1
  fi
done
for f in /usr/lib/gcc/x86_64-linux-gnu/*/libasan.so /usr/lib/gcc/x86_64-linux-gnu/*/libubsan.so; do
  if [[ -e $f ]]; then echo "  ✔ $(basename "$f")（$(dirname "$f")）"; else echo "  ✘ サニタイザの実行時ライブラリがありません" >&2; fail=1; fi
done
if [[ ${1:-} == --fuzz ]]; then
  # libFuzzer をリンクできるか（実行時ライブラリまで）を確かめる
  if printf 'int LLVMFuzzerTestOneInput(const char *d, unsigned long n) { (void)d; (void)n; return 0; }\n' |
    clang -x c -fsanitize=fuzzer,address -o /dev/null - >/dev/null 2>&1; then
    echo "  ✔ $(clang --version | head -1)（libFuzzer をリンクできる）"
  else
    echo "  ✘ clang で libFuzzer をリンクできません" >&2
    fail=1
  fi
fi
if ((fail != 0)); then
  echo "結果：失敗"
  exit 1
fi
echo "結果：成功"
