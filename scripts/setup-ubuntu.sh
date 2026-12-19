#!/usr/bin/env bash
# y2-remote フェーズ0 の開発に必要なパッケージを Ubuntu に導入する。
# 何度実行しても同じ結果になる（冪等）。導入済みのものは apt がスキップする。
#
# 使い方:
#   sudo ./scripts/setup-ubuntu.sh
#
# 導入するもの:
#   golang-go : gateway / mockhelper / ipc のビルドとテスト（Go 1.22 以上が必要）
#   ffmpeg    : mockhelper がテスト映像（libx264, testsrc2）を生成するのに使う
#   git       : リポジトリ管理
set -euo pipefail

if [[ ${EUID} -ne 0 ]]; then
  echo "このスクリプトは root 権限が必要です: sudo $0" >&2
  exit 1
fi

PACKAGES=(golang-go ffmpeg git)

missing=()
for p in "${PACKAGES[@]}"; do
  if ! dpkg-query -W -f='${Status}' "$p" 2>/dev/null | grep -q "install ok installed"; then
    missing+=("$p")
  fi
done

if ((${#missing[@]} == 0)); then
  echo "必要なパッケージはすべて導入済みです: ${PACKAGES[*]}"
else
  echo "導入するパッケージ: ${missing[*]}"
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "${missing[@]}"
fi

# 確認
echo "--- 確認 ---"
go version
ffmpeg -hide_banner -encoders 2>/dev/null | grep -q libx264 \
  && echo "ffmpeg: libx264 エンコーダあり" \
  || { echo "警告: ffmpeg に libx264 エンコーダが見つかりません" >&2; exit 1; }
