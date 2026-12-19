#!/usr/bin/env bash
# helper-linux（フェーズ2）の試作と実装に必要なパッケージを Ubuntu に導入する。
# 何度実行しても同じ結果になる（冪等）。導入済みのものは apt がスキップする。
# システムの設定（gdm、gnome-remote-desktop、ufw、グループなど）は変更しない。パッケージの導入だけを行う。
#
# 使い方:
#   sudo ./scripts/setup-helper-linux.sh             # VA-API のドライバは intel-media-va-driver（free 版）
#   sudo ./scripts/setup-helper-linux.sh --non-free  # 代わりに intel-media-va-driver-non-free（multiverse）を入れる
#
# 導入するもの:
#   gstreamer1.0-plugins-ugly : x264enc（ソフトウェアの H.264 エンコーダ。VA-API がないときの代替）
#   gstreamer1.0-plugins-bad  : vah264enc / vah264lpenc（VA-API の H.264 エンコーダ）、h264parse
#   intel-media-va-driver     : Intel Iris Plus G7（Ice Lake）用の VA-API ドライバ（iHD）
#   vainfo                    : VA-API のエンコード対応（VAEntrypointEncSlice / EncSliceLP）の確認用
# 導入済みのもの（参考）: gstreamer1.0-pipewire（pipewiresrc）、gstreamer1.0-tools、plugins-base/good、ffmpeg
set -euo pipefail

if [[ ${EUID} -ne 0 ]]; then
  echo "このスクリプトは root 権限が必要です: sudo $0" >&2
  exit 1
fi

driver=intel-media-va-driver
case ${1:-} in
  --non-free) driver=intel-media-va-driver-non-free ;;
  '') ;;
  *)
    echo "不明な引数: $1" >&2
    exit 2
    ;;
esac

PACKAGES=(gstreamer1.0-plugins-ugly gstreamer1.0-plugins-bad "$driver" vainfo)

missing=()
for p in "${PACKAGES[@]}"; do
  if ! dpkg-query -W -f='${Status}' "$p" 2>/dev/null | grep -q "install ok installed"; then
    missing+=("$p")
  fi
done

if ((${#missing[@]} == 0)); then
  echo "必要なパッケージはすべて導入済みです: ${PACKAGES[*]}"
else
  echo "導入します: ${missing[*]}"
  apt-get update
  apt-get install -y --no-install-recommends "${missing[@]}"
fi

echo
echo "== GStreamer の要素"
for e in pipewiresrc x264enc vah264enc vah264lpenc h264parse; do
  if gst-inspect-1.0 --exists "$e" 2>/dev/null; then
    echo "  $e : あり"
  else
    echo "  $e : なし"
  fi
done
echo
echo "VA-API の確認は、デスクトップにログインした状態で（/dev/dri/renderD128 の ACL が付いてから）、root ではなく自分のユーザーで"
echo "  vainfo --display drm --device /dev/dri/renderD128 | grep -E 'H264|Driver'"
echo "を実行してください（root で実行すると、利用者の権限での可否が分からないため、ここでは実行しない）"
