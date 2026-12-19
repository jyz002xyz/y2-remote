#!/bin/bash
# Check that the Go toolchain in use is the one pinned by the "toolchain" lines in go.work and every go.mod.
# Release builds and CI call this so that binaries are never built with an older Go (whose standard library may
# have known vulnerabilities). Distribution Go packages may set GOTOOLCHAIN=local in go.env; set GOTOOLCHAIN=auto
# so that the go command downloads the pinned toolchain (verified through the Go checksum database).
set -euo pipefail
cd "$(dirname "$0")/.."

mapfile -t files < <(printf '%s\n' go.work */go.mod)
want=""
for f in "${files[@]}"; do
  t=$(sed -n 's/^toolchain[[:space:]]\{1,\}\(go[0-9.]*\)[[:space:]]*$/\1/p' "$f")
  if [[ -z $t ]]; then
    echo "FAIL $f has no toolchain line" >&2
    exit 1
  fi
  if [[ -n $want && $t != "$want" ]]; then
    echo "FAIL toolchain lines differ: $want and $t ($f)" >&2
    exit 1
  fi
  want=$t
done

have=$(go env GOVERSION)
if [[ $have != "$want" ]]; then
  echo "FAIL go is $have, but the pinned toolchain is $want (GOTOOLCHAIN=$(go env GOTOOLCHAIN); set GOTOOLCHAIN=auto)" >&2
  exit 1
fi
echo "ok   go toolchain $have (pinned in ${#files[@]} files)"
