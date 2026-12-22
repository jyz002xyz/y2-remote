#!/bin/bash
# Measures the Japanese conversion's quality with the project's own list (gateway/internal/conv/testdata/ja-eval.tsv)
# and Mozc's evaluation list (src/data/dictionary_oss/evaluation.tsv at the commit of build.sh). Mozc's list is
# downloaded into a temporary directory for the test only; it is not kept in the repository.
#
# Usage: scripts/dict-ja/eval.sh [-v]   (-v lists the readings whose first candidate is not the expected text)
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

MOZC_COMMIT=$(sed -n 's/^MOZC_COMMIT=\([0-9a-f]*\).*/\1/p' "$here/build.sh")
EVAL_SHA256=ab21f0ca69269669457dbf3b859dc18fa112307883f1bfa6f398eff4c9087418
curl -fsSL --retry 3 -o "$work/evaluation.tsv" "https://raw.githubusercontent.com/google/mozc/$MOZC_COMMIT/src/data/dictionary_oss/evaluation.tsv"
echo "$EVAL_SHA256  $work/evaluation.tsv" | sha256sum -c --quiet

show=
[[ ${1:-} == -v ]] && show=1
cd "$repo/gateway"
Y2_MOZC_EVAL=$work/evaluation.tsv Y2_SHOW_MISSES=$show go test -count=1 -run 'TestQuality|TestSpeedAndMemory' -v ./internal/conv |
  grep -E 'own list|Mozc|words|miss:|^(ok|FAIL|---)'
