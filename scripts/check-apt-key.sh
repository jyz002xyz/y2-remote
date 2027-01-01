#!/usr/bin/env bash
# Checks that the public key for the apt repository is the expected file, byte for byte: in the source, or in a built .deb.
# A change in its base64 text cannot be seen by eye, and whoever adds the repository trusts this key for packages that are
# installed as root. To replace the key, change the sum and the fingerprints here as well:
#   primary key (certifies only)  3B343F7E97DF020C75D1D6CD4F8AE23031085C5A
#   signing keys, to 2029-12-31   12EBB010097026752C4529B22516C3FAC22D4C62  838A25D53BB46AF346032FB325EA78BC84132C8A
#
# Usage: ./scripts/check-apt-key.sh [file.deb]
set -euo pipefail
want=22e8bd6361b9560de2b989e8a34605634ccba84058473e11345a46c2ba70dcbc
if (($# == 0)); then
  what=packaging/y2-remote.asc
  got=$(sha256sum <"$(dirname "$0")/../$what")
else
  what="the key in $1"
  got=$(dpkg-deb --fsys-tarfile "$1" | tar -xO ./usr/share/keyrings/y2-remote.asc | sha256sum)
fi
if [[ ${got%% *} != "$want" ]]; then
  echo "$what is not the expected public key for apt (SHA-256 ${got%% *})" >&2
  exit 1
fi
echo "$what is the expected public key for apt"
