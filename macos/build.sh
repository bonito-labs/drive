#!/bin/sh
# Usage: build.sh [--debug] [--dmg] OUT_DIR [VERSION]. Makes OUT_DIR/Bonito Drive.app.
# --debug builds for this computer only, unstripped and fast, for tests.
# --dmg also makes OUT_DIR/Bonito Drive.dmg, the app beside a link to /Applications.
# CODESIGN_IDENTITY signs for real; NOTARY_PROFILE (a notarytool keychain profile) notarises too.
set -eu
debug= dmg=
while :; do
    case ${1:-} in
    --debug) debug=1 ;;
    --dmg) dmg=1 ;;
    *) break ;;
    esac
    shift
done
[ $# -ge 1 ] || { echo "usage: $0 [--debug] [--dmg] OUT_DIR [VERSION]" >&2; exit 2; }
mac=$(cd "$(dirname "$0")" && pwd)
repo=$(dirname "$mac")
mkdir -p "$1"
out=$(cd "$1" && pwd)
version=${2:-0.1.0}
identity=${CODESIGN_IDENTITY:--}
scratch=${SWIFT_SCRATCH:-${TMPDIR:-/tmp}/bonito-macos-build}
# Never over an installed app: an older product has the same name.
case "$out" in /Applications*|"$HOME"/Applications*) echo "Build somewhere else than $out." >&2; exit 2 ;; esac

work=$(mktemp -d "${TMPDIR:-/tmp}/bonito-app.XXXXXX")
trap 'rm -rf "$work"' EXIT
app="$work/Bonito Drive.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Helpers" "$app/Contents/Resources"

if [ -n "$debug" ]; then
    archs=$(uname -m | sed 's/x86_64/amd64/')
    config=debug
    swiftarchs=
else
    archs="arm64 amd64"
    config=release
    swiftarchs="--arch arm64 --arch x86_64"
fi
for arch in $archs; do
    (cd "$repo" && CGO_ENABLED=0 GOOS=darwin GOARCH=$arch go build -trimpath \
        -ldflags "-s -w -X github.com/bonito-labs/drive/internal/cli.Version=$version" -o "$work/bonito-$arch" ./cmd/bonito)
done
if [ -n "$debug" ]; then
    mv "$work/bonito-$archs" "$app/Contents/Helpers/bonito"
else
    lipo -create "$work/bonito-arm64" "$work/bonito-amd64" -output "$app/Contents/Helpers/bonito"
fi

# Before signing, which seals what is in the app.
cp "$repo/LICENSE" "$app/Contents/Resources/"
if [ -f "$repo/NOTICE" ]; then cp "$repo/NOTICE" "$app/Contents/Resources/"; fi
(cd "$repo" && GOOS= GOARCH= go run ./packaging/notices -targets darwin/arm64,darwin/amd64 -out "$app/Contents/Resources/THIRD_PARTY_NOTICES")

set -- --package-path "$mac" --scratch-path "$scratch" --cache-path "$scratch/cache" -c $config
# $swiftarchs is a list of options, or nothing.
swift build "$@" $swiftarchs --product Bonito
cp "$(swift build "$@" $swiftarchs --show-bin-path)/Bonito" "$app/Contents/MacOS/Bonito Drive"
[ -n "$debug" ] || strip -x "$app/Contents/MacOS/Bonito Drive"
swift run "$@" MakeIcon "$work/Bonito.iconset"
iconutil -c icns "$work/Bonito.iconset" -o "$app/Contents/Resources/Bonito.icns"

cat > "$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleIdentifier</key><string>com.bonitolabs.bonito-drive</string>
    <key>CFBundleName</key><string>Bonito Drive</string>
    <key>CFBundleDisplayName</key><string>Bonito Drive</string>
    <key>CFBundleExecutable</key><string>Bonito Drive</string>
    <key>CFBundleIconFile</key><string>Bonito</string>
    <key>CFBundlePackageType</key><string>APPL</string>
    <key>CFBundleShortVersionString</key><string>$version</string>
    <key>CFBundleVersion</key><string>$version</string>
    <key>LSMinimumSystemVersion</key><string>14.0</string>
    <key>LSFileQuarantineEnabled</key><true/>
    <key>NSNetworkVolumesUsageDescription</key><string>Bonito Drive shows your drive as a folder.</string>
    <key>NSAppTransportSecurity</key>
    <dict>
        <key>NSAllowsLocalNetworking</key><true/>
        <key>NSAllowsArbitraryLoadsInWebContent</key><true/>
    </dict>
</dict>
</plist>
PLIST
plutil -lint "$app/Contents/Info.plist" >/dev/null

sign() {
    if [ "$identity" = - ]; then
        codesign --force --options runtime --sign - "$@"
    else
        codesign --force --options runtime --timestamp --sign "$identity" "$@"
    fi
}
sign --identifier com.bonitolabs.bonito-drive.cli "$app/Contents/Helpers/bonito"
sign "$app"
codesign --verify --deep --strict "$app"

if [ -n "${NOTARY_PROFILE:-}" ]; then
    ditto -c -k --keepParent "$app" "$work/Bonito Drive.zip"
    xcrun notarytool submit "$work/Bonito Drive.zip" --keychain-profile "$NOTARY_PROFILE" --wait
    xcrun stapler staple "$app"
fi

rm -rf "$out/Bonito Drive.app"
ditto "$app" "$out/Bonito Drive.app"
codesign --verify --deep --strict "$out/Bonito Drive.app"
du -sh "$out/Bonito Drive.app"

if [ -n "$dmg" ]; then
    mkdir "$work/image"
    ditto "$app" "$work/image/Bonito Drive.app"
    ln -s /Applications "$work/image/Applications"
    hdiutil create -quiet -ov -format UDZO -fs HFS+ -volname "Bonito Drive" -srcfolder "$work/image" "$out/Bonito Drive.dmg"
    if [ "$identity" != - ]; then codesign --force --timestamp --sign "$identity" "$out/Bonito Drive.dmg"; fi
    if [ -n "${NOTARY_PROFILE:-}" ]; then
        xcrun notarytool submit "$out/Bonito Drive.dmg" --keychain-profile "$NOTARY_PROFILE" --wait
        xcrun stapler staple "$out/Bonito Drive.dmg"
    fi
    du -sh "$out/Bonito Drive.dmg"
fi
