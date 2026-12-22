#!/bin/bash
# Measures swipe typing (web/swipe.js) on recorded swipes of FUTO's swipe.futo.org dataset (MIT, Copyright (c) 2025
# FUTO; https://huggingface.co/datasets/futo-org/swipe.futo.org), at a fixed revision: the first 60 MB of its test
# split (about 11,600 swipes). They are downloaded into a temporary directory for the measurement only and are not kept
# in the repository. The weights in web/swipe.js were chosen on the dev split, not on these.
#
# The swipes were made on phones, on a keyboard of 422x170 px or so with the usual staggered rows; the own keyboard is
# wider, its rows are lower and its middle row starts further left, so real use will differ.
#
# Usage: scripts/dict-en/swipe-eval.sh [STEP]   (STEP: every STEP-th swipe; default 1, about 40 seconds)
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

BASE=https://huggingface.co/datasets/futo-org/swipe.futo.org/resolve/d71bf5fd7f45b3e7c2ed2d76a21b0dbd3b4ba566
SWIPES_SHA256=e0add66a6bc9ce415e46c7e6941d424258281022fd00868142feeab3c4707ced # of the first 60000001 bytes
LAYOUT_SHA256=1965ecd59c9e4bff89446bb56ff3a2d0070b16eeae4ce424ce08b06ed6864632
curl -fsSL --retry 3 -r 0-60000000 -o "$work/swipes.jsonl" "$BASE/test.jsonl"
curl -fsSL --retry 3 -o "$work/qwerty.json" "$BASE/swipe-5/layouts/qwerty.json"
echo "$SWIPES_SHA256  $work/swipes.jsonl" | sha256sum -c --quiet
echo "$LAYOUT_SHA256  $work/qwerty.json" | sha256sum -c --quiet
node "$here/swipe-eval.js" "$repo/web" "$work/swipes.jsonl" "$work/qwerty.json" "${1:-1}"
