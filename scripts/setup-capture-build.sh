#!/usr/bin/env bash
# Installs on Ubuntu the packages needed to prototype and build y2-capture (the C program that does the capture and the
# front of the video pipeline; approach (d), decided 2026-12-15). **Run as root**
# (sudo ./scripts/setup-capture-build.sh [--fuzz]).
# Running it more than once gives the same result (idempotent); nothing already installed is reinstalled. Only apt is
# used; no external repository is added.
# The system configuration (gdm, gnome-remote-desktop, ufw, groups, etc.) is not changed; it only installs packages.
#
# Installs:
#   libpipewire-0.3-dev              : libpipewire's C API (pw_stream etc.); also pulls in libspa-0.2-dev (SPA POD and metadata definitions)
#   libspa-0.2-dev                   : named explicitly (pulled in by the above, but used directly)
#   libgstreamer1.0-dev              : GStreamer's C API (gst_parse_launch etc.)
#   libgstreamer-plugins-base1.0-dev : appsrc (gstreamer-app-1.0) and video info (gstreamer-video-1.0)
#   gcc, make, pkg-config            : already installed (only checked). The AddressSanitizer and
#                                      UndefinedBehaviorSanitizer runtimes (libasan8, libubsan1) come with gcc
#   with --fuzz: clang and libclang-rt-dev (the libFuzzer and sanitizer runtimes; clang alone cannot link them
#                because of --no-install-recommends; found in the 2026-12-15 run)
#
# To undo: sudo apt-get remove <the packages above> (then sudo apt-get autoremove if nothing else uses them)
set -euo pipefail

if [[ ${EUID} -ne 0 ]]; then
  echo "this script needs root: sudo $0 ${*:-}" >&2
  exit 1
fi

PACKAGES=(libpipewire-0.3-dev libspa-0.2-dev libgstreamer1.0-dev libgstreamer-plugins-base1.0-dev gcc make pkg-config)
case ${1:-} in
  --fuzz) PACKAGES+=(clang libclang-rt-dev) ;;
  '') ;;
  *)
    echo "usage: sudo $0 [--fuzz]" >&2
    exit 2
    ;;
esac

installed() { dpkg-query -W -f='${Status}' "$1" 2>/dev/null | grep -q "install ok installed"; }

missing=()
for p in "${PACKAGES[@]}"; do
  installed "$p" || missing+=("$p")
done

if ((${#missing[@]} == 0)); then
  echo "unchanged: all required packages are already installed (${PACKAGES[*]})"
else
  echo "installing: ${missing[*]}"
  apt-get update
  apt-get install -y --no-install-recommends "${missing[@]}"
fi

echo
echo "== Check (found by pkg-config)"
fail=0
for m in libpipewire-0.3 libspa-0.2 gstreamer-1.0 gstreamer-app-1.0 gstreamer-video-1.0; do
  if v=$(pkg-config --modversion "$m" 2>/dev/null); then
    echo "  ok   $m $v"
  else
    echo "  FAIL $m not found" >&2
    fail=1
  fi
done
for f in /usr/lib/gcc/x86_64-linux-gnu/*/libasan.so /usr/lib/gcc/x86_64-linux-gnu/*/libubsan.so; do
  if [[ -e $f ]]; then echo "  ok   $(basename "$f") ($(dirname "$f"))"; else echo "  FAIL sanitizer runtime library missing" >&2; fail=1; fi
done
if [[ ${1:-} == --fuzz ]]; then
  # Can libFuzzer be linked (including its runtime)
  if printf 'int LLVMFuzzerTestOneInput(const char *d, unsigned long n) { (void)d; (void)n; return 0; }\n' |
    clang -x c -fsanitize=fuzzer,address -o /dev/null - >/dev/null 2>&1; then
    echo "  ok   $(clang --version | head -1) (can link libFuzzer)"
  else
    echo "  FAIL clang cannot link libFuzzer" >&2
    fail=1
  fi
fi
if ((fail != 0)); then
  echo "result: FAILED"
  exit 1
fi
echo "result: OK"
