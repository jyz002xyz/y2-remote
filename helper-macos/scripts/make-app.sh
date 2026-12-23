#!/bin/sh
# Builds Y2RemoteHelper.app (docs/HELPER-MACOS.md section 7) on macOS with the Swift toolchain (CI: the macOS runner).
#
#   helper-macos/scripts/make-app.sh [OUTDIR]
#
# OUTDIR (default: helper-macos/.build/app) receives Y2RemoteHelper.app and Y2RemoteHelper.zip. The app is a universal
# binary (arm64 and x86_64; set ARCHS="arm64" for one architecture), carries ipc/keychars/keychars.json as a resource,
# and is signed ad hoc with the hardened runtime. The Mac that runs it re-signs it ad hoc (decision D4), so this
# signature only makes the bundle valid for checking.
#
# Environment: VERSION (default 0.0.0), BUILD (default 1), ARCHS (default "arm64 x86_64"), CODESIGN_IDENTITY (default "-",
# ad hoc; a "Developer ID Application: …" identity for a release).
set -eu
identity=${CODESIGN_IDENTITY:--}

here=$(cd "$(dirname "$0")/.." && pwd)
repo=$(cd "$here/.." && pwd)
out=${1:-"$here/.build/app"}
version=${VERSION:-0.0.0}
build=${BUILD:-1}
archs=${ARCHS:-"arm64 x86_64"}

if [ "$(uname -s)" != Darwin ]; then
	echo "make-app.sh: macOS only" >&2
	exit 2
fi
case $version in *[!0-9.]* | "") echo "make-app.sh: invalid VERSION" >&2; exit 2 ;; esac
case $build in *[!0-9.]* | "") echo "make-app.sh: invalid BUILD" >&2; exit 2 ;; esac

set --
for a in $archs; do
	case $a in arm64 | x86_64) ;; *) echo "make-app.sh: unknown architecture $a" >&2; exit 2 ;; esac
	set -- "$@" --arch "$a"
done
[ $# -gt 0 ] || { echo "make-app.sh: ARCHS is empty" >&2; exit 2; }

cd "$here"
swift build -c release --product helper-macos "$@"
bin=$(swift build -c release --product helper-macos "$@" --show-bin-path)
exe="$bin/helper-macos"
[ -x "$exe" ] || { echo "make-app.sh: $exe was not built" >&2; exit 1; }

app="$out/Y2RemoteHelper.app"
rm -rf "$app" "$out/Y2RemoteHelper.zip"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp "$exe" "$app/Contents/MacOS/Y2RemoteHelper"
cp "$here/Resources/Info.plist" "$app/Contents/Info.plist"
plutil -replace CFBundleShortVersionString -string "$version" "$app/Contents/Info.plist"
plutil -replace CFBundleVersion -string "$build" "$app/Contents/Info.plist"
printf 'APPL????' > "$app/Contents/PkgInfo"
cp "$repo/ipc/keychars/keychars.json" "$app/Contents/Resources/keychars.json"
for l in en ja; do
	mkdir -p "$app/Contents/Resources/$l.lproj"
	cp "$here/Resources/$l.lproj/InfoPlist.strings" "$app/Contents/Resources/$l.lproj/InfoPlist.strings"
	plutil -lint "$app/Contents/Resources/$l.lproj/InfoPlist.strings"
done
plutil -lint "$app/Contents/Info.plist"
plutil -lint "$here/Resources/helper.entitlements"

# Every requested architecture is in the binary
for a in $archs; do
	lipo "$app/Contents/MacOS/Y2RemoteHelper" -verify_arch "$a"
done

# Notarization needs a secure timestamp, which an ad hoc signature cannot have
timestamp=--timestamp
if [ "$identity" = - ]; then timestamp=--timestamp=none; fi
codesign --force --options runtime "$timestamp" --entitlements "$here/Resources/helper.entitlements" \
	--identifier io.github.y2remote.helper --sign "$identity" "$app"
codesign --verify --strict --verbose=2 "$app"
codesign --display --verbose=2 "$app" 2>&1 | grep -E '^(Identifier|Format|CodeDirectory|Signature)='

(cd "$out" && ditto -c -k --keepParent Y2RemoteHelper.app Y2RemoteHelper.zip)
echo "built $app"
echo "built $out/Y2RemoteHelper.zip"
