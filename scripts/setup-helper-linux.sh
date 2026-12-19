#!/usr/bin/env bash
# Installs the packages needed to prototype and implement helper-linux (phase 2) on Ubuntu.
# Running it more than once gives the same result (idempotent); apt skips what is already installed.
# The system configuration (gdm, gnome-remote-desktop, ufw, groups, etc.) is not changed; it only installs packages.
#
# Usage:
#   sudo ./scripts/setup-helper-linux.sh             # VA-API driver: intel-media-va-driver (free)
#   sudo ./scripts/setup-helper-linux.sh --non-free  # installs intel-media-va-driver-non-free (multiverse) instead
#
# Installs:
#   gstreamer1.0-plugins-ugly : x264enc (software H.264 encoder; the fallback without VA-API)
#   gstreamer1.0-plugins-bad  : vah264enc / vah264lpenc (VA-API H.264 encoders), h264parse
#   intel-media-va-driver     : VA-API driver (iHD) for Intel Iris Plus G7 (Ice Lake)
#   vainfo                    : to check VA-API encode support (VAEntrypointEncSlice / EncSliceLP)
# Already installed (for reference): gstreamer1.0-pipewire (pipewiresrc), gstreamer1.0-tools, plugins-base/good, ffmpeg
set -euo pipefail

if [[ ${EUID} -ne 0 ]]; then
  echo "this script needs root: sudo $0" >&2
  exit 1
fi

driver=intel-media-va-driver
case ${1:-} in
  --non-free) driver=intel-media-va-driver-non-free ;;
  '') ;;
  *)
    echo "unknown argument: $1" >&2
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
  echo "all required packages are already installed: ${PACKAGES[*]}"
else
  echo "installing: ${missing[*]}"
  apt-get update
  apt-get install -y --no-install-recommends "${missing[@]}"
fi

echo
echo "== GStreamer elements"
for e in pipewiresrc x264enc vah264enc vah264lpenc h264parse; do
  if gst-inspect-1.0 --exists "$e" 2>/dev/null; then
    echo "  $e : available"
  else
    echo "  $e : missing"
  fi
done
echo
echo "To check VA-API, while logged in to the desktop (after /dev/dri/renderD128 has its ACL), run as your own user, not root:"
echo "  vainfo --display drm --device /dev/dri/renderD128 | grep -E 'H264|Driver'"
echo "(it is not run here: as root it would not show whether the user's permissions are enough)"
