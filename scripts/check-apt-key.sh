#!/usr/bin/env bash
# Checks that the public key for the apt repository is the expected file, byte for byte: in the source, or as a built .deb
# installs it. A change in its base64 text cannot be seen by eye, and whoever adds the repository trusts this key for
# packages that are installed as root. To replace the key, change the sum and the fingerprints here as well, and run
# scripts/test-packaging.sh with nfpm and gpg, which looks at the fingerprints:
#   primary key (certifies only)  3B343F7E97DF020C75D1D6CD4F8AE23031085C5A
#   signing keys, to 2029-12-31   12EBB010097026752C4529B22516C3FAC22D4C62  838A25D53BB46AF346032FB325EA78BC84132C8A
# In a .deb it has to be the only thing that apt could trust or read.
#
# Usage: ./scripts/check-apt-key.sh [file.deb]
set -euo pipefail
want=22e8bd6361b9560de2b989e8a34605634ccba84058473e11345a46c2ba70dcbc
fail() {
  echo "$what: $1" >&2
  exit 1
}
(($# <= 1)) || { echo "usage: $0 [file.deb] (one at a time)" >&2; exit 2; }
if (($# == 0)); then
  what=packaging/y2-remote.asc
  key=$(dirname "$0")/../$what
else
  what=$1
  dir=$(mktemp -d)
  trap 'rm -rf "$dir"' EXIT
  # Unpacked as on a computer, so that no second entry for the same place can hide
  dpkg-deb -x "$1" "$dir"
  key=$dir/usr/share/keyrings/y2-remote.asc
  found=$(cd "$dir" && find . \( -path './etc/apt*' -o -path './usr/share/keyrings*' \) ! -type d | sort)
  [[ $found == ./usr/share/keyrings/y2-remote.asc ]] || fail "what apt could read should be the one key: ${found:-nothing}"
fi
[[ -f $key && ! -L $key ]] || fail "no public key for apt"
got=$(sha256sum <"$key")
[[ ${got%% *} == "$want" ]] || fail "not the expected public key for apt (SHA-256 ${got%% *})"
echo "$what: the expected public key for apt"
