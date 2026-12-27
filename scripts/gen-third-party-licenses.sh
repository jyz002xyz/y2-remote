#!/usr/bin/env bash
# Writes, as Markdown on standard output, the list of Go modules built into the executables (gateway, helper-linux)
# and their licenses (make licenses writes it to THIRD_PARTY_LICENSES.md).
# Modules are counted with `go version -m`, so only those actually linked are listed. License texts are copied from
# the modules' LICENSE files etc.
# The license type is identified from features of the text. If it cannot be identified, the script fails (check by
# hand and add it).
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
(cd gateway && CGO_ENABLED=0 go build -o "$tmp/gateway" ./cmd/gateway)
(cd helper-linux && CGO_ENABLED=0 go build -o "$tmp/helper-linux" ./cmd/helper-linux)
modcache=$(go env GOMODCACHE)
goroot=$(go env GOROOT)

classify() {
  local f=$1
  if grep -q 'Apache License' "$f" && grep -q 'Version 2.0' "$f"; then echo Apache-2.0
  elif grep -q 'Mozilla Public License' "$f"; then echo MPL-2.0
  elif grep -qi 'Permission is hereby granted, free of charge' "$f"; then echo MIT
  elif grep -q 'Neither the name' "$f"; then echo BSD-3-Clause
  elif grep -q 'Redistributions in binary form' "$f"; then echo BSD-2-Clause
  elif grep -qiE 'ISC License|Permission to use, copy, modify, (and/or|and) distribute this software for any' "$f"; then echo ISC
  else echo unknown
  fi
}

# Upper-case letters in module paths become !lower-case in the module cache
escape() { sed -E 's/([A-Z])/!\L\1/g' <<<"$1"; }

go version -m "$tmp/gateway" "$tmp/helper-linux" | awk '$1 == "dep" && index($2, "github.com/jyz002xyz/y2-remote/") != 1 { print $2, $3 }' | sort -u >"$tmp/deps"
{
  echo "# Third-party licenses"
  echo
  echo "The Go modules built into the y2-remote executables (y2-remote-gateway, helper-linux), and their licenses."
  echo "This list is generated with \`make licenses\` (scripts/gen-third-party-licenses.sh)."
  echo "y2-capture (C) links its libraries (GLib, GStreamer, PipeWire; all LGPL-2.1 or later) dynamically and embeds none of them statically."
  echo "The terminal of the browser client uses xterm.js, copied unchanged into web/vendor/xterm/. The rest of the client (web/) uses"
  echo "no external libraries. Its word suggestion dictionary (web/dict/en.*.txt) is built from"
  echo "SCOWL (Kevin Atkinson and others; permissive, web/dict/LICENSE-SCOWL.txt) and Google Books Ngram counts (CC BY 3.0); see NOTICE."
  echo "The gateway's Japanese conversion dictionary (web/dict/ja.*.bin, not served to the browser) is converted from the Mozc"
  echo "dictionary files (BSD-3-Clause, NAIST and ICOT notices, Okinawa public domain data; web/dict/LICENSE-mozc-dictionary.txt); see NOTICE."
  echo
  echo "| Module | Version | License |"
  echo "|---|---|---|"
  echo "| Go standard library | $(go env GOVERSION) | BSD-3-Clause |"
} >"$tmp/head"
: >"$tmp/body"
while read -r mod ver; do
  dir="$modcache/$(escape "$mod")@$ver"
  lic=$(find "$dir" -maxdepth 1 -type f \( -iname 'LICENSE*' -o -iname 'COPYING*' -o -iname 'LICENCE*' \) | sort | head -1)
  if [[ -z $lic ]]; then
    echo "license file not found: $mod@$ver" >&2
    exit 1
  fi
  kind=$(classify "$lic")
  if [[ $kind == unknown ]]; then
    echo "cannot identify the license type: $mod@$ver ($lic)" >&2
    exit 1
  fi
  echo "| $mod | $ver | $kind |" >>"$tmp/head"
  {
    echo
    echo "## $mod $ver ($kind)"
    echo
    echo '```'
    cat "$lic"
    echo '```'
  } >>"$tmp/body"
  # Copy the NOTICE if there is one (Apache-2.0 section 4(d))
  for n in "$dir"/NOTICE*; do
    [[ -f $n ]] || continue
    { echo; echo "NOTICE ($mod):"; echo; echo '```'; cat "$n"; echo '```'; } >>"$tmp/body"
  done
done <"$tmp/deps"
# The files in web/vendor/ (web/test/vendor.test.js holds their checksums)
while read -r mod ver lic; do
  kind=$(classify "$lic")
  if [[ $kind != MIT ]]; then
    echo "unexpected license type: $mod@$ver ($lic)" >&2
    exit 1
  fi
  echo "| $mod | $ver | $kind |" >>"$tmp/head"
  {
    echo
    echo "## $mod $ver ($kind)"
    echo
    echo '```'
    cat "$lic"
    echo '```'
  } >>"$tmp/body"
done <<'END'
@xterm/xterm 6.0.0 web/vendor/xterm/LICENSE
@xterm/addon-unicode11 0.9.0 web/vendor/xterm/LICENSE.addon-unicode11
END
cat "$tmp/head"
echo
echo "## Go standard library (BSD-3-Clause)"
echo
echo '```'
# The standard library's license. A distribution's Go may have no LICENSE in GOROOT; then use the one from
# golang.org/x/sys, which has the same text (The Go Authors, BSD-3-Clause)
golic=$goroot/LICENSE
if [[ ! -f $golic ]]; then
  golic=$(find "$modcache/golang.org/x" -maxdepth 2 -name LICENSE -path '*/sys@*' | sort | tail -1)
fi
grep -q 'The Go Authors' "$golic" || { echo "the Go license text was not found" >&2; exit 1; }
cat "$golic"
echo '```'
cat "$tmp/body"
