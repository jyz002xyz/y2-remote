#!/usr/bin/env bash
# 実行ファイル（gateway・helper-linux）に組み込まれる Go のモジュールと、そのライセンスの一覧を、
# Markdown で標準出力に書く（make licenses が THIRD_PARTY_LICENSES.md に書く）。
# モジュールは `go version -m` で、実際にリンクされたものだけを数える。ライセンスの本文はモジュールの LICENSE などから写す。
# ライセンスの種類は本文の特徴から判定する。判定できなければ失敗する（手で確かめて足す）。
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

# モジュールのパスの大文字は、モジュールキャッシュでは !小文字 になる
escape() { sed -E 's/([A-Z])/!\L\1/g' <<<"$1"; }

go version -m "$tmp/gateway" "$tmp/helper-linux" | awk '$1 == "dep" && index($2, "github.com/jyz002xyz/y2-remote/") != 1 { print $2, $3 }' | sort -u >"$tmp/deps"
{
  echo "# サードパーティのライセンス"
  echo
  echo "y2-remote の実行ファイル（y2-remote-gateway・helper-linux）に組み込まれる Go のモジュールと、そのライセンスです。"
  echo "この一覧は \`make licenses\`（scripts/gen-third-party-licenses.sh）で作ります。"
  echo "y2-capture（C）はライブラリ（GLib・GStreamer・PipeWire。いずれも LGPL-2.1 以降）を動的にリンクし、静的には組み込みません。"
  echo "ブラウザ用のクライアント（web/）は外部のライブラリを使いません。"
  echo
  echo "| モジュール | 版 | ライセンス |"
  echo "|---|---|---|"
  echo "| Go の標準ライブラリ | $(go env GOVERSION) | BSD-3-Clause |"
} >"$tmp/head"
: >"$tmp/body"
while read -r mod ver; do
  dir="$modcache/$(escape "$mod")@$ver"
  lic=$(find "$dir" -maxdepth 1 -type f \( -iname 'LICENSE*' -o -iname 'COPYING*' -o -iname 'LICENCE*' \) | sort | head -1)
  if [[ -z $lic ]]; then
    echo "ライセンスのファイルが見つかりません: $mod@$ver" >&2
    exit 1
  fi
  kind=$(classify "$lic")
  if [[ $kind == unknown ]]; then
    echo "ライセンスの種類を判定できません: $mod@$ver（$lic）" >&2
    exit 1
  fi
  echo "| $mod | $ver | $kind |" >>"$tmp/head"
  {
    echo
    echo "## $mod $ver（$kind）"
    echo
    echo '```'
    cat "$lic"
    echo '```'
  } >>"$tmp/body"
  # NOTICE があれば写す（Apache-2.0 の 4(d)）
  for n in "$dir"/NOTICE*; do
    [[ -f $n ]] || continue
    { echo; echo "NOTICE（$mod）:"; echo; echo '```'; cat "$n"; echo '```'; } >>"$tmp/body"
  done
done <"$tmp/deps"
cat "$tmp/head"
echo
echo "## Go の標準ライブラリ（BSD-3-Clause）"
echo
echo '```'
# 標準ライブラリのライセンス。ディストリビューションの Go には GOROOT に LICENSE がないことがあるので、
# そのときは本文が同じ golang.org/x/sys（The Go Authors、BSD-3-Clause）のものを使う
golic=$goroot/LICENSE
if [[ ! -f $golic ]]; then
  golic=$(find "$modcache/golang.org/x" -maxdepth 2 -name LICENSE -path '*/sys@*' | sort | tail -1)
fi
grep -q 'The Go Authors' "$golic" || { echo "Go のライセンスの本文が見つかりません" >&2; exit 1; }
cat "$golic"
echo '```'
cat "$tmp/body"
