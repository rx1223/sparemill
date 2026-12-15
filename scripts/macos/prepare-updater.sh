#!/usr/bin/env bash
# Fetch the pinned Sparkle distribution and compile its command-line driver.
set -euo pipefail
stage=${1:?Usage: prepare-updater.sh temporary-directory}
source_dir=$(cd "$(dirname "$0")" && pwd)
version=2.10.1
mkdir -p "$stage/vendor" "$stage/source"

verified_archive() {
  local supplied=$1 archive=$2 url=$3 expected=$4
  if [[ -n $supplied ]]; then
    cp "$supplied" "$stage/$archive"
  else
    curl --fail --silent --show-error --location --retry 2 --proto '=https' --proto-redir '=https' \
      -o "$stage/$archive" "$url"
  fi
  (cd "$stage" && printf '%s  %s\n' "$expected" "$archive" | shasum -a 256 -c -)
}

verified_archive "${SPAREMILL_SPARKLE_ARCHIVE:-}" binary.tar.xz \
  "https://github.com/sparkle-project/Sparkle/releases/download/$version/Sparkle-$version.tar.xz" \
  1a856d2a9edb8e628de88121d7be04cf0e2167f8641650b78fca00b14244cf27
verified_archive "${SPAREMILL_SPARKLE_SOURCE:-}" source.tar.gz \
  "https://codeload.github.com/sparkle-project/Sparkle/tar.gz/refs/tags/$version" \
  cd6f47568af791c2d2bb49da6a55519b1726ecaad7dad032c9f86590953ff3a9
tar -xf "$stage/binary.tar.xz" -C "$stage/vendor" ./Sparkle.framework ./LICENSE ./bin
tar -xf "$stage/source.tar.gz" -C "$stage/source" --strip-components 2 "Sparkle-$version/sparkle-cli"

bundle="$stage/SpareMill Updater.app"
contents="$bundle/Contents"
mkdir -p "$contents/MacOS" "$contents/Frameworks" "$contents/Resources"
ditto --norsrc "$stage/vendor/Sparkle.framework" "$contents/Frameworks/Sparkle.framework"
cp "$stage/vendor/LICENSE" "$contents/Resources/Sparkle-LICENSE.txt"
xcrun clang -O2 -fobjc-arc -mmacosx-version-min=12.0 -arch arm64 -arch x86_64 \
  '-DSPU_OBJC_DIRECT=__attribute__((objc_direct))' '-DSPU_OBJC_DIRECT_MEMBERS=__attribute__((objc_direct_members))' \
  -F "$stage/vendor" -I "$stage/source" -framework Sparkle -framework Cocoa -Wl,-rpath,@executable_path/../Frameworks \
  "$source_dir/UpdateMain.m" "$stage/source/SPUCommandLineDriver.m" "$stage/source/SPUCommandLineUserDriver.m" \
  -o "$contents/MacOS/sparkle"
cat > "$contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>dev.sparemill.updater</string>
<key>CFBundleName</key><string>SpareMill Updater</string>
<key>CFBundleExecutable</key><string>sparkle</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleVersion</key><string>$version</string>
<key>CFBundleShortVersionString</key><string>$version</string>
<key>LSUIElement</key><true/>
<key>LSMinimumSystemVersion</key><string>12.0</string>
<key>NSAppTransportSecurity</key><dict><key>NSAllowsLocalNetworking</key><true/></dict>
</dict></plist>
PLIST

identity=${SPAREMILL_APPLICATION_IDENTITY:-${LOCAL_CI_APPLICATION_IDENTITY:-}}
framework="$contents/Frameworks/Sparkle.framework"
if [[ -n $identity ]]; then
  sign=(--force --sign "$identity" --options runtime --timestamp)
  codesign "${sign[@]}" "$framework/Versions/B/XPCServices/Installer.xpc"
  codesign "${sign[@]}" --preserve-metadata=entitlements "$framework/Versions/B/XPCServices/Downloader.xpc"
  codesign "${sign[@]}" "$framework/Versions/B/Autoupdate"
  codesign "${sign[@]}" "$framework/Versions/B/Updater.app"
  codesign "${sign[@]}" "$framework"
  codesign "${sign[@]}" "$bundle"
else
  codesign --force --sign - --timestamp=none "$bundle"
fi
codesign --verify --deep --strict --all-architectures "$bundle"
