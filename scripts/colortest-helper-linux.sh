#!/usr/bin/env bash
# Checks on the real GPU that VA-API encoding does not shift colors or rows in the video (added 2026-12-15;
# docs/ARCHITECTURE.md).
#
# Encodes a known pattern with the same pipeline as helper-linux (only the source is videotestsrc instead of
# pipewiresrc), decodes it back with ffmpeg's software decoder, and compares pixel by pixel. Screen sharing, input and
# the gateway are not touched. For each size it checks that the encoder and color conversion path the helper picks
# (vapostproc / videoconvert / x264enc) passes, and also prints the results of the VA-API paths it did not pick, for
# reference (a record that the paths that shift do shift).
# The Go test runs with a temporary XDG_CONFIG_HOME and XDG_STATE_HOME (XDG_RUNTIME_DIR stays real for PipeWire);
# they are checked against the resident y2-remote paths (scripts/lib/test-sandbox.sh).
#
# Usage: ./scripts/colortest-helper-linux.sh [--capture] ["WIDTHxHEIGHT ..."]   (default: 7 sizes such as 1280x720 1536x960)
#   --capture: also check the y2-capture path (PipeWire -> y2-capture -> the rest of the same pipeline). The known
#              pattern is fed into PipeWire with pipewiresink and read by y2-capture (the screen is not touched). Runs make in capture/
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/lib/test-sandbox.sh
y2_sandbox_init
for tool in gst-launch-1.0 ffmpeg; do
  command -v "$tool" >/dev/null || { echo "$tool not found" >&2; exit 1; }
done
tmp=$(mktemp -d /tmp/y2-colortest.XXXXXX)
trap 'rm -rf "$tmp"' EXIT
y2_sandbox_env "$tmp"
# Keep go's own settings file (it lives under the real XDG_CONFIG_HOME)
GOENV=$(go env GOENV)
export GOENV XDG_CONFIG_HOME="$tmp/config" XDG_STATE_HOME="$tmp/state"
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
