#!/usr/bin/env bash
# Run on macOS with Go and Apple's command-line tools installed.
set -euo pipefail

if [[ $(uname -s) != Darwin ]]; then
  echo 'The macOS bundles require codesign and ditto on macOS.' >&2
  exit 1
fi
application_identity=${SPAREMILL_APPLICATION_IDENTITY:-${LOCAL_CI_APPLICATION_IDENTITY:-}}
installer_identity=${SPAREMILL_INSTALLER_IDENTITY:-${LOCAL_CI_INSTALLER_IDENTITY:-}}
notary_profile=${SPAREMILL_NOTARY_PROFILE:-${LOCAL_CI_NOTARY_PROFILE:-}}
vendor_pkg=${SPAREMILL_MULTIPASS_PKG:-${LOCAL_CI_MULTIPASS_PKG:-}}
if [[ -n $notary_profile && ( -z $application_identity || -z $installer_identity ) ]]; then
  echo 'Set SPAREMILL_APPLICATION_IDENTITY and SPAREMILL_INSTALLER_IDENTITY for a notarized build.' >&2
  exit 2
fi
cd "$(dirname "$0")/.."
mkdir -p dist
stage=$(mktemp -d "$PWD/dist/.sparemill-build.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT
assets=()
version=$(go run ./cmd/coordinator -version)
if [[ ! $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo 'Expected a three-part numeric application version.' >&2
  exit 1
fi
update_key=${SPAREMILL_UPDATE_PUBLIC_KEY:-R/KrQQ7nF2y9hMMrt+hZHcfBfKP/Frpa24tOGLVvtg8=}
if [[ ! $update_key =~ ^[A-Za-z0-9+/]{43}=$ ]]; then
  echo 'Expected a base64-encoded 32-byte Ed25519 public key.' >&2
  exit 1
fi
./scripts/macos/prepare-updater.sh "$stage/updater"
xcrun swift -module-cache-path "$stage/swift-cache" scripts/macos/build-icons.swift scripts/macos/icons "$stage"
for role in runner coordinator; do
  iconutil -c icns "$stage/$role.iconset" -o "$stage/$role.icns"
done

sign_app() {
  local bundle=$1 backend=$2 target
  local targets=("$bundle/Contents/MacOS/$backend" "$bundle")
  for target in "${targets[@]}"; do
    if [[ -n $application_identity ]]; then
      codesign --force --options runtime --timestamp --sign "$application_identity" "$target"
    else
      codesign --force --sign - --timestamp=none "$target"
    fi
  done
  codesign --verify --deep --strict --all-architectures "$bundle"
}

for arch in arm64 x64; do
  goarch=$arch
  macarch=$arch
  if [[ $arch == x64 ]]; then goarch=amd64; macarch=x86_64; fi
  for role in runner coordinator; do
    case $role in
      runner) native_flag=SPAREMILL_RUNNER; name='SpareMill Runner'; chinese_name='余力共享端'; network_en='Connect to your team Coordinator and the temporary CI virtual machine on this Mac.'; network_zh='连接团队 Coordinator 及这台 Mac 上的临时 CI 虚拟机。' ;;
      coordinator) native_flag=SPAREMILL_COORDINATOR; name='SpareMill Coordinator'; chinese_name='余力管理端'; network_en='Connect to the devices you pair with this Coordinator.'; network_zh='连接与此 Coordinator 配对的团队设备。' ;;
    esac
    exe="sparemill-$role"
    bundle="$stage/$arch/$name.app"
    mkdir -p "$bundle/Contents/MacOS" "$bundle/Contents/Helpers" "$bundle/Contents/Resources"
    ditto --norsrc "$stage/updater/SpareMill Updater.app" "$bundle/Contents/Helpers/SpareMill Updater.app"
    native_view=scripts/macos/NativeCoordinator.swift
    if [[ $role == runner ]]; then native_view=scripts/macos/NativeRunner.swift; fi
    xcrun swiftc -O -swift-version 5 -parse-as-library -module-cache-path "$stage/swift-cache" \
      -D "$native_flag" -target "$macarch-apple-macos14.0" scripts/macos/RunnerMenu.swift scripts/macos/NativePanel.swift scripts/macos/DesktopPolicy.swift scripts/macos/UpdateReminder.swift "$native_view" \
      -o "$bundle/Contents/MacOS/sparemill-desktop"
    cp "$stage/$role.icns" "$bundle/Contents/Resources/AppIcon.icns"
    cp "scripts/macos/icons/$role-menu.svg" "$bundle/Contents/Resources/MenuIcon.svg"
    # Only Coordinator uses Security.framework to access GitHub App keys.
    cgo=0
    if [[ $role == coordinator ]]; then cgo=1; fi
    CGO_ENABLED=$cgo GOOS=darwin GOARCH=$goarch CC=clang MACOSX_DEPLOYMENT_TARGET=14.0 \
      CGO_CFLAGS="-arch $macarch" CGO_LDFLAGS="-arch $macarch" \
      go build -trimpath -buildvcs=false -ldflags='-s -w -B gobuildid' -o "$bundle/Contents/MacOS/$exe" "./cmd/$role"
    # macOS Local Network privacy identifies the responsible app by its Mach-O UUID.
    xcrun dwarfdump --uuid "$bundle/Contents/MacOS/sparemill-desktop" | grep -Eq '^UUID: [0-9A-Fa-f-]{36} '
    xcrun dwarfdump --uuid "$bundle/Contents/MacOS/$exe" | grep -Eq '^UUID: [0-9A-Fa-f-]{36} '
    cat > "$bundle/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>CFBundleExecutable</key><string>sparemill-desktop</string>
  <key>CFBundleIdentifier</key><string>dev.local-ci.$role</string>
  <key>CFBundleName</key><string>$name</string>
  <key>CFBundleDisplayName</key><string>$name</string>
  <key>NSAppTransportSecurity</key><dict><key>NSAllowsLocalNetworking</key><true/></dict>
  <key>NSLocalNetworkUsageDescription</key><string>$network_en</string>
  <key>CFBundleIconFile</key><string>AppIcon.icns</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>LSMinimumSystemVersion</key><string>14.0</string>
  <key>CFBundleShortVersionString</key><string>$version</string>
  <key>CFBundleVersion</key><string>$version</string>
  <key>SUPublicEDKey</key><string>$update_key</string>
  <key>SUVerifyUpdateBeforeExtraction</key><true/>
  <key>SURequireSignedFeed</key><true/>
  <key>SUEnableAutomaticChecks</key><false/>
  <key>CFBundleDevelopmentRegion</key><string>en</string>
  <key>CFBundleInfoDictionaryVersion</key><string>6.0</string>
  <key>LSUIElement</key><true/>
</dict></plist>
PLIST
    plutil -lint "$bundle/Contents/Info.plist"
    for language in en zh-Hans; do
      display_name=$name
      network_usage=$network_en
      if [[ $language == zh-Hans ]]; then display_name=$chinese_name; network_usage=$network_zh; fi
      resources="$bundle/Contents/Resources/$language.lproj"
      mkdir -p "$resources"
      printf '"CFBundleDisplayName" = "%s";\n"CFBundleName" = "%s";\n' "$display_name" "$display_name" > "$resources/InfoPlist.strings"
      printf '"NSLocalNetworkUsageDescription" = "%s";\n' "$network_usage" >> "$resources/InfoPlist.strings"
      plutil -lint "$resources/InfoPlist.strings"
    done
    cp docs/third-party-notices.txt "$bundle/Contents/Resources/"
    sign_app "$bundle" "$exe"
    asset="$exe-macos-$arch.zip"
    ditto -c -k --norsrc --keepParent "$bundle" "$stage/$asset"
    assets+=("$asset")

    linux_dir="$exe-linux-$arch"
    mkdir -p "$stage/$linux_dir"
    cp docs/third-party-notices.txt "$stage/$linux_dir/"
    CGO_ENABLED=0 GOOS=linux GOARCH=$goarch go build -trimpath -buildvcs=false -ldflags='-s -w' -o "$stage/$linux_dir/$exe" "./cmd/$role"
    cat > "$stage/$linux_dir/start-$role" <<LAUNCHER
#!/bin/sh
set -eu
cd "\$(dirname "\$0")"
exec "./$exe" "\$@"
LAUNCHER
    chmod +x "$stage/$linux_dir/start-$role"
    asset="$linux_dir.tar.gz"
    # Omit the build account, file provenance and macOS metadata.
    COPYFILE_DISABLE=1 /usr/bin/tar --no-xattrs --no-mac-metadata --uid 0 --gid 0 --uname root --gname root \
      -czf "$stage/$asset" -C "$stage" "$linux_dir"
    assets+=("$asset")
  done
  runner_uuid=$(xcrun dwarfdump --uuid "$stage/$arch/SpareMill Runner.app/Contents/MacOS/sparemill-desktop" | awk '{print $2}')
  coordinator_uuid=$(xcrun dwarfdump --uuid "$stage/$arch/SpareMill Coordinator.app/Contents/MacOS/sparemill-desktop" | awk '{print $2}')
  if [[ $runner_uuid == "$coordinator_uuid" ]]; then
    echo "Runner and Coordinator need distinct macOS network identities ($arch)." >&2
    exit 1
  fi
done

# One download per role for Mac users, regardless of the computer's processor.
for role in runner coordinator; do
  case $role in
    runner) name='SpareMill Runner' ;;
    coordinator) name='SpareMill Coordinator' ;;
  esac
  exe="sparemill-$role"
  bundle="$stage/universal/$name.app"
  mkdir -p "$stage/universal"
  ditto --norsrc "$stage/arm64/$name.app" "$bundle"
  lipo -create "$stage/arm64/$name.app/Contents/MacOS/$exe" \
    "$stage/x64/$name.app/Contents/MacOS/$exe" -output "$bundle/Contents/MacOS/$exe"
  lipo -verify_arch arm64 "$bundle/Contents/MacOS/$exe"
  lipo -verify_arch x86_64 "$bundle/Contents/MacOS/$exe"
  desktop=Contents/MacOS/sparemill-desktop
  lipo -create "$stage/arm64/$name.app/$desktop" "$stage/x64/$name.app/$desktop" -output "$bundle/$desktop"
  lipo -verify_arch arm64 "$bundle/$desktop"
  lipo -verify_arch x86_64 "$bundle/$desktop"
  sign_app "$bundle" "$exe"
  asset="$exe-macos-universal.zip"
  ditto -c -k --norsrc --keepParent "$bundle" "$stage/$asset"
  assets+=("$asset")
done

# The macOS employee installer includes the verified vendor components offline.
asset='sparemill-runner-macos-universal.pkg'
installer_args=(--runner-zip "$stage/sparemill-runner-macos-universal.zip" --output "$stage/$asset")
if [[ -n $vendor_pkg ]]; then
  installer_args+=(--multipass-pkg "$vendor_pkg")
fi
./scripts/package-macos-runner.sh "${installer_args[@]}"
assets+=("$asset")

# Source builds can create packages with the public key alone. Official release
# builds also generate the two feeds, after all archive signatures are final.
if [[ ${SPAREMILL_SIGN_UPDATES:-0} == 1 ]]; then
  ./scripts/macos/sign-update-feeds.sh "$stage/updater/vendor/bin" "$stage" "$version" "$update_key"
  assets+=(appcast-runner.xml appcast-coordinator.xml)
fi

# Publish only this run's artifacts after every build and signature check succeeded.
(cd "$stage" && shasum -a 256 "${assets[@]}" > SHA256SUMS.txt && shasum -a 256 -c SHA256SUMS.txt)
for asset in "${assets[@]}" SHA256SUMS.txt; do
  mv -f "$stage/$asset" dist/
done
