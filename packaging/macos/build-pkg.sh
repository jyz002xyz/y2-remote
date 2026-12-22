#!/bin/sh
# Builds dist/y2-remote_<version>_macos.pkg on macOS (docs/HELPER-MACOS.md section 10): the gateway, y2-remotectl, the
# web client, the helper app and the LaunchAgent templates, for installation into one user's home directory.
#
#   packaging/macos/build-pkg.sh [VERSION]      VERSION: 1.2.3 or 1.2.3-rc.1 (default 0.0.0-dev)
#
# Without further settings the programs are signed ad hoc, with the hardened runtime, and the package is not signed: good
# for testing, but macOS refuses to open such a package after a download unless the user allows it. For a release
# (needs the Apple Developer Program):
#   Y2_SIGN_APP         identity for the programs, "Developer ID Application: …"
#   Y2_SIGN_INSTALLER   identity for the package, "Developer ID Installer: …"
#   Y2_NOTARY_KEY, Y2_NOTARY_KEY_ID, Y2_NOTARY_ISSUER   App Store Connect API key (path of the .p8 file) and its IDs:
#                       the package is notarized and the ticket is stapled to it
# The signing settings go together: all, the two identities only, or none.
set -eu

die() {
	echo "build-pkg.sh: $*" >&2
	exit 1
}

[ "$(uname -s)" = Darwin ] || die "macOS only"
repo=$(cd "$(dirname "$0")/../.." && pwd)
here="$repo/packaging/macos"
version=${1:-0.0.0-dev}
printf '%s\n' "$version" | grep -Eqx '[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?' || die "the version must look like 1.2.3 or 1.2.3-rc.1"
number=${version%%-*}

sign_app=${Y2_SIGN_APP:-}
sign_installer=${Y2_SIGN_INSTALLER:-}
notary_key=${Y2_NOTARY_KEY:-}
if [ -n "$sign_app" ] && [ -z "$sign_installer" ]; then die "Y2_SIGN_INSTALLER is missing"; fi
if [ -z "$sign_app" ] && [ -n "$sign_installer" ]; then die "Y2_SIGN_APP is missing"; fi
if [ -n "$notary_key" ]; then
	[ -n "$sign_app" ] || die "only a signed package can be notarized"
	[ -n "${Y2_NOTARY_KEY_ID:-}" ] && [ -n "${Y2_NOTARY_ISSUER:-}" ] || die "Y2_NOTARY_KEY_ID and Y2_NOTARY_ISSUER are missing"
fi

work="$repo/dist/pkg"
rm -rf "$work"
root="$work/root"
prog="$root/Applications/y2-remote"
mkdir -p "$prog/launchd" "$work/packages"

# The helper app (universal, hardened runtime, no entitlements)
VERSION=$number CODESIGN_IDENTITY="${sign_app:--}" "$repo/helper-macos/scripts/make-app.sh" "$work/app"
ditto "$work/app/Y2RemoteHelper.app" "$root/Applications/Y2RemoteHelper.app"

# The Go programs for both architectures, with the flags of the Makefile
for p in gateway y2-remotectl; do
	for a in arm64 amd64; do
		(cd "$repo/gateway" && CGO_ENABLED=0 GOOS=darwin GOARCH=$a go build -trimpath -buildvcs=false \
			-ldflags "-s -w $([ "$p" = gateway ] && echo "-X main.version=$version")" -o "$work/$p-$a" "./cmd/$p")
	done
	lipo -create -output "$prog/$p" "$work/$p-arm64" "$work/$p-amd64"
	if [ -n "$sign_app" ]; then
		codesign --force --options runtime --timestamp --identifier "io.github.y2remote.$p" --sign "$sign_app" "$prog/$p"
	else
		codesign --force --options runtime --timestamp=none --identifier "io.github.y2remote.$p" --sign - "$prog/$p"
	fi
	codesign --verify --strict "$prog/$p"
done

cp -R "$repo/web" "$prog/web"
rm -rf "$prog/web/test"
cp "$repo"/helper-macos/launchd/*.plist "$prog/launchd/"
cp "$here/y2-remote-agents" "$prog/"
cp "$repo/LICENSE" "$repo/NOTICE" "$repo/THIRD_PARTY_LICENSES.md" "$prog/"
chmod -R u=rwX,go=rX "$root"
chmod 0755 "$prog/y2-remote-agents"

# The app must land in ~/Applications even if macOS knows a copy of it somewhere else
pkgbuild --analyze --root "$root" "$work/components.plist"
plutil -replace 0.BundleIsRelocatable -bool NO "$work/components.plist"
mkdir "$work/scripts"
cp "$here/scripts/postinstall" "$work/scripts/"
chmod 0755 "$work/scripts/postinstall"
pkgbuild --root "$root" --component-plist "$work/components.plist" --scripts "$work/scripts" \
	--identifier io.github.y2remote.pkg --version "$number" --install-location / "$work/packages/y2-remote-component.pkg"
sed "s|@VERSION@|$number|g" "$here/distribution.xml.in" >"$work/distribution.xml"

pkg="$repo/dist/y2-remote_${version}_macos.pkg"
rm -f "$pkg"
set -- --distribution "$work/distribution.xml" --resources "$here/resources" --package-path "$work/packages"
if [ -n "$sign_installer" ]; then set -- "$@" --sign "$sign_installer" --timestamp; fi
productbuild "$@" "$pkg"

if [ -n "$notary_key" ]; then
	# --wait also succeeds for a rejected package, so the answer is checked
	xcrun notarytool submit "$pkg" --key "$notary_key" --key-id "$Y2_NOTARY_KEY_ID" --issuer "$Y2_NOTARY_ISSUER" \
		--wait --timeout 30m --output-format plist >"$work/notary.plist"
	status=$(plutil -extract status raw "$work/notary.plist")
	[ "$status" = Accepted ] || die "notarization: $status"
	xcrun stapler staple "$pkg"
	spctl --assess --type install --verbose "$pkg"
else
	echo "note: not notarized" >&2
fi
echo "built $pkg"
