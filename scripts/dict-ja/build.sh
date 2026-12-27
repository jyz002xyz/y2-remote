#!/bin/bash
# Builds the Japanese conversion dictionary of the own keyboard (web/dict/ja.<fingerprint>.bin; gateway/internal/conv).
#
#   source: Mozc's open-source dictionary (src/data/dictionary_oss) at a fixed commit: the words (dictionary00.txt to
#           dictionary09.txt; mostly IPAdic, NAIST/ICOT notice; the Okinawa dictionary, public domain; Google's
#           additions, BSD), the connection costs and the part-of-speech ids. The license is
#           web/dict/LICENSE-mozc-dictionary.txt (Mozc's LICENSE, unchanged) and NOTICE.
#
# Each file is checked against its SHA-256 below. The output's name carries the first 16 hex digits of its SHA-256;
# the gateway reads only a file whose name matches its content, and never serves it to pages. The previous ja.*.bin
# is removed. The same sources give the same file.
#
# Usage: scripts/dict-ja/build.sh [WORK_DIR]
#   WORK_DIR keeps the downloads between runs (default: a new temporary directory). Downloads about 97 MB.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
if (($#)); then
  work=$1
  mkdir -p "$work"
else
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
fi

MOZC_COMMIT=63b631a422b8fffb37cfd409720c6056e053f784 # 2026-12-15
BASE=https://raw.githubusercontent.com/google/mozc/$MOZC_COMMIT
SUMS="
44cdd923b91ea9199293abecc2762c70c87dbf1e581c027a94c416368d1a648c  LICENSE
6b1de66bc6fa30e0b45dc45b8c8f6c57bd78aff923c261a3efffac8eb86f7bac  README.txt
07aa59453223ecbff74739b5219da7bfdc6a3691a6f8a13a56fc2d4d509432c5  connection_single_column.txt
5b81c3daccdb4cd61606d61f136ed1f553df64ffde3f3ebcb586e389fb298f83  dictionary00.txt
1cc98c17fb138adacfa380074519923b3509fa6b153eb2bb71ca0889e090c80a  dictionary01.txt
5541d559213a80dfd63c81b1e6976f20d5321342103cdb1e3b8aeb727fb4f99f  dictionary02.txt
2f40116c3fc09edea0989f2856f556a34d25f1cc239b56e7243e175c30290a8f  dictionary03.txt
1b08889c527afc3dad403f89452d1fc60187fed8131eb1101ffadb0ecb82bc9a  dictionary04.txt
614b4b8246173e68d80bfaae897dfb4990eac3ee9c8bb2eedc3c1f2a3d681d00  dictionary05.txt
f22dd6184e46e49ec302b42746626af3d4e0ecd269b3b96316e57343af777c34  dictionary06.txt
d05ecfb3d4e4ae721637dba56ff63057255ebb8e350b0e2996796df9323a5755  dictionary07.txt
b5446c22b68efed2f8b070abd8b127d352a74c21398e59ab40dbf5b4f8ae8906  dictionary08.txt
1258bf824c44186917a6501884f336b7c04aad1983e7d7e60573800ef39aa886  dictionary09.txt
07a05a268c3783b7e02b36e4aa591555a2dd19a1f3c93891576740761c154f2d  id.def
"

cd "$work"
while read -r sum name; do
  [[ -z $name ]] && continue
  if [[ $name == LICENSE ]]; then url=$BASE/LICENSE; else url=$BASE/src/data/dictionary_oss/$name; fi
  if [[ ! -s $name ]]; then curl -fsSL --retry 3 -o "$name.part" "$url" && mv "$name.part" "$name"; fi
  echo "$sum  $name" | sha256sum -c --quiet
done <<<"$SUMS"

# the license kept with the dictionary is Mozc's LICENSE as it is
cmp LICENSE "$repo/web/dict/LICENSE-mozc-dictionary.txt"

rm -f "$repo"/web/dict/ja.*.bin
(cd "$repo/gateway" && go run ./cmd/dict-ja -mozc "$work" -out "$repo/web/dict")
