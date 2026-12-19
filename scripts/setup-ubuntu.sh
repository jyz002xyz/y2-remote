#!/usr/bin/env bash
# Installs the packages needed for y2-remote phase 0 development on Ubuntu.
# Running it more than once gives the same result (idempotent); apt skips what is already installed.
#
# Usage:
#   sudo ./scripts/setup-ubuntu.sh
#
# Installs:
#   golang-go : building and testing gateway / mockhelper / ipc (Go 1.22 or later)
#   ffmpeg    : used by mockhelper to generate the test video (libx264, testsrc2)
#   git       : repository management
set -euo pipefail

if [[ ${EUID} -ne 0 ]]; then
  echo "this script needs root: sudo $0" >&2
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
  echo "all required packages are already installed: ${PACKAGES[*]}"
else
  echo "installing: ${missing[*]}"
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "${missing[@]}"
fi

# Check
echo "--- check ---"
go version
if ffmpeg -hide_banner -encoders 2>/dev/null | grep -q libx264; then
  echo "ffmpeg: libx264 encoder available"
else
  echo "warning: ffmpeg has no libx264 encoder" >&2
  exit 1
fi
