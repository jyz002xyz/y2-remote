#!/usr/bin/env bash
# VA-API のエンコードで映像の色や行がずれないことを、実機の GPU で確かめる（2026-12-15 追加。docs/ARCHITECTURE.md）。
#
# helper-linux と同じパイプライン（元だけ pipewiresrc の代わりに videotestsrc）で既知の模様をエンコードし、
# ffmpeg のソフトウェアの復号器で戻して、画素ごとに比べる。画面の共有・入力・ゲートウェイには触れない。
# 大きさごとに、helper が選ぶエンコーダと色の変換の経路（vapostproc / videoconvert / x264enc）が合格することを確かめ、
# 選ばなかった VA-API の経路の結果も参考として出す（ずれる経路がずれることの記録）。
#
# 使い方: ./scripts/colortest-helper-linux.sh [--capture] ["幅x高さ ..."]   （既定は 1280x720 1536x960 など 7 通り）
#   --capture：y2-capture の経路（PipeWire → y2-capture → 同じパイプラインの残り）でも確かめる。既知の模様を
#              pipewiresink で PipeWire に流して y2-capture に読ませる（画面には触れない）。capture/ を make する
set -euo pipefail
cd "$(dirname "$0")/.."
for tool in gst-launch-1.0 ffmpeg; do
  command -v "$tool" >/dev/null || { echo "$tool がありません" >&2; exit 1; }
done
export Y2_VA_COLORTEST=1
run=TestVAColorHardware
if [[ ${1:-} == --capture ]]; then
  shift
  command make -s -C capture out/y2-capture
  export Y2_CAPTURE_COLORTEST=$PWD/capture/out/y2-capture
  run='TestVAColorHardware|TestCaptureColorHardware'
fi
if [[ $# -gt 0 ]]; then export Y2_VA_COLORTEST_SIZES="$*"; fi
go test -count=1 -run "$run" -v ./helper-linux/internal/video/
