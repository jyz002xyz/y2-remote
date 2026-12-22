#!/bin/bash
# Builds the English dictionary of the own keyboard's suggestions (web/dict/en.<fingerprint>.txt; web/suggest.js).
#
#   words:  SCOWL 2020.12.07 (Kevin Atkinson; permissive, notice kept: NOTICE), size 50 and below, English and
#           American spellings: words, capitalized words and names; no possessives, no accented words. Plus the
#           common contractions of contractions.txt
#   counts: Google Books Ngram, English 1-grams, version 3 (2020-02-17; CC BY 3.0: NOTICE), summed over all years
#
# Each line of the output is "word<TAB>score" with score = round(10 * log10(count)), best first. The name carries the
# first 16 hex digits of the file's SHA-256 (the gateway serves only a file whose name matches its content, and lets
# it be cached for long). The previous en.*.txt is removed.
#
# Usage: scripts/dict-en/build.sh [WORK_DIR]
#   WORK_DIR keeps the downloads and counts between runs (default: a new temporary directory). The 24 count files are
#   reused when present. Downloads: SCOWL (2.5 MB) and the 24 shards of the 1-grams (about 6.4 GB, streamed; only the
#   counts of the dictionary's words are kept). Takes about 15 to 30 minutes.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
work=${1:-$(mktemp -d)}
mkdir -p "$work/counts"
cd "$work"

SCOWL_URL=http://downloads.sourceforge.net/wordlist/scowl-2020.12.07.tar.gz
SCOWL_SHA256=5587667caa20c4891390c2d42dbb4d5c4c3f41bee77af1457ece3ba23fb859cc
NGRAM_BASE=https://storage.googleapis.com/books/ngrams/books/20200217/eng
MIN_SCORE=35             # words seen fewer than about 3,000 times are left out
CONTRACTION_COUNT=50000000

# 1. the words
if [[ ! -s scowl.tar.gz ]]; then curl -fsSL --retry 3 -o scowl.tar.gz.part "$SCOWL_URL" && mv scowl.tar.gz.part scowl.tar.gz; fi
echo "$SCOWL_SHA256  scowl.tar.gz" | sha256sum -c --quiet
rm -rf scowl && mkdir scowl && tar -xzf scowl.tar.gz -C scowl
final=$(echo scowl/scowl-*/final)
lists=()
for kind in words upper; do
  for spell in english american; do
    for size in 10 20 35 40 50; do
      [[ -f $final/$spell-$kind.$size ]] && lists+=("$final/$spell-$kind.$size")
    done
  done
done
grep -v '^#' "$here/contractions.txt" | grep -v '^$' | LC_ALL=C sort -u >contractions.txt
{ cat "${lists[@]}" | iconv -f latin1 -t utf-8 | grep -E '^[A-Za-z]+$'; cat contractions.txt; } | LC_ALL=C sort -u >words.txt
echo "words: $(wc -l <words.txt)"

# 2. the counts (each shard: the words of words.txt and their match counts summed over the years)
for i in $(seq 0 23); do
  out=$(printf 'counts/%05d.tsv' "$i")
  [[ -s $out ]] && continue
  curl -fsSL --retry 3 "$(printf '%s/1-%05d-of-00024.gz' "$NGRAM_BASE" "$i")" | gunzip |
    LC_ALL=C awk -F'\t' 'NR == FNR { want[$1] = 1; next }
      ($1 in want) { s = 0; for (i = 2; i <= NF; i++) { split($i, a, ","); s += a[2] } c[$1] += s }
      END { for (w in c) if (c[w] > 0) printf "%s\t%d\n", w, c[w] }' words.txt - >"$out.part"
  mv "$out.part" "$out"
  echo "shard $i: $(wc -l <"$out") words"
done

# 3. the dictionary
tmp=$(mktemp "$repo/web/dict/.en.XXXXXX")
{
  echo "# y2-remote English suggestion dictionary: word<TAB>round(10*log10(count))."
  echo "# Words: SCOWL 2020.12.07, Copyright 2000-2018 Kevin Atkinson and others (see NOTICE)."
  echo "# Counts: Google Books Ngram Viewer, English 1-grams v3 (20200217), CC BY 3.0 (see NOTICE)."
  cat counts/*.tsv | LC_ALL=C awk -F'\t' -v min="$MIN_SCORE" -v cc="$CONTRACTION_COUNT" '
    NR == FNR { contr[$1] = 1; next }
    { c[$1] += $2 }
    END {
      for (w in contr) if (!(w in c) || c[w] < cc) c[w] = cc
      for (w in c) {
        if (length(w) == 1 && w != "a" && w != "I") continue  # single letters other than "a" and "I"
        s = int(10 * log(c[w]) / log(10) + 0.5)
        if (s >= min) printf "%s\t%d\n", w, s
      }
    }' contractions.txt - | LC_ALL=C sort -t$'\t' -k2,2nr -k1,1
} >"$tmp"
sum=$(sha256sum "$tmp" | cut -c1-16)
rm -f "$repo"/web/dict/en.*.txt
mv "$tmp" "$repo/web/dict/en.$sum.txt"
chmod 0644 "$repo/web/dict/en.$sum.txt"
echo "web/dict/en.$sum.txt: $(grep -vc '^#' "$repo/web/dict/en.$sum.txt") words, $(wc -c <"$repo/web/dict/en.$sum.txt") bytes"
