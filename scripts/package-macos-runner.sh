#!/usr/bin/env bash
# Assemble a self-contained macOS Installer from a universal Runner ZIP and Canonical's release.
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd)
runner_zip="$repo/dist/sparemill-runner-macos-universal.zip"
output="$repo/dist/sparemill-runner-macos-universal.pkg"
vendor_pkg=${SPAREMILL_MULTIPASS_PKG:-${LOCAL_CI_MULTIPASS_PKG:-}}
usage() {
  echo "Usage: $0 [--runner-zip PATH] [--output PATH] [--multipass-pkg PATH]"
  echo "Set SPAREMILL_INSTALLER_IDENTITY to sign the resulting product archive."
  echo "Set SPAREMILL_NOTARY_PROFILE to submit, staple and check a Developer ID-signed build."
}
while [[ $# -gt 0 ]]; do
  case "$1" in
    --help|-h) usage; exit 0 ;;
    --runner-zip|--output|--multipass-pkg)
      if [[ $# -lt 2 || -z $2 ]]; then usage >&2; exit 2; fi
      case "$1" in
        --runner-zip) runner_zip=$2 ;;
        --output) output=$2 ;;
        --multipass-pkg) vendor_pkg=$2 ;;
      esac
      shift 2 ;;
    *) usage >&2; exit 2 ;;
  esac
done

if [[ $(uname -s) != Darwin ]]; then echo "Run the installer build on macOS." >&2; exit 1; fi
application_identity=${SPAREMILL_APPLICATION_IDENTITY:-${LOCAL_CI_APPLICATION_IDENTITY:-}}
installer_identity=${SPAREMILL_INSTALLER_IDENTITY:-${LOCAL_CI_INSTALLER_IDENTITY:-}}
notary_profile=${SPAREMILL_NOTARY_PROFILE:-${LOCAL_CI_NOTARY_PROFILE:-}}
if [[ -n $notary_profile && -z $installer_identity ]]; then
  echo 'Set SPAREMILL_INSTALLER_IDENTITY to notarize the installer.' >&2; exit 2
fi
if [[ ! -f "$runner_zip" ]]; then echo "Missing Runner ZIP: $runner_zip" >&2; exit 1; fi
mkdir -p "$(dirname "$output")"
stage=$(mktemp -d "$(dirname "$output")/.sparemill-installer.XXXXXXXX")
stage=$(cd "$stage" && pwd)
trap 'rm -rf "$stage"' EXIT
vendor_version='1.17.2'
vendor_archive="multipass-${vendor_version}+mac-Darwin"
vendor_digest='87bea28b67857eda23d61a5c5133dfd08da6bd082002d44585aa02bbb46dff0a'
if [[ -n "$vendor_pkg" ]]; then
  cp "$vendor_pkg" "$stage/vendor.pkg"
else
  curl --fail --location --silent --show-error --retry 2 --proto '=https' --proto-redir '=https' \
    -o "$stage/vendor.pkg" "https://github.com/canonical/multipass/releases/download/v$vendor_version/$vendor_archive.pkg"
fi
(cd "$stage" && printf '%s  vendor.pkg\n' "$vendor_digest" | shasum -a 256 -c -)
LC_ALL=C pkgutil --check-signature "$stage/vendor.pkg" > "$stage/signature.txt"
if ! grep -Fq '1. Developer ID Installer: Canonical Group Limited (X4QN7LTP59)' "$stage/signature.txt" ||
   ! grep -Fq 'Notarization: trusted by the Apple notary service' "$stage/signature.txt"; then
  echo 'Multipass must be signed by Canonical Group Limited and notarized by Apple.' >&2; exit 1
fi

mkdir "$stage/input" "$stage/components" "$stage/raw" "$stage/resources" "$stage/apps"
ditto -x -k "$runner_zip" "$stage/input"
app='SpareMill Runner.app'
bundle="$stage/apps/$app"
ditto --norsrc "$stage/input/$app" "$bundle"
plist="$bundle/Contents/Info.plist"
if [[ $(plutil -extract CFBundleIdentifier raw -o - "$plist") != dev.local-ci.runner ]]; then
  echo 'Expected the SpareMill Runner application.' >&2; exit 1
fi
version=$(plutil -extract CFBundleShortVersionString raw -o - "$plist")
if [[ ! $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then echo 'Invalid application version.' >&2; exit 1; fi
exe="$bundle/Contents/MacOS/sparemill-runner"
lipo -verify_arch arm64 "$exe"
lipo -verify_arch x86_64 "$exe"
if [[ $(plutil -extract CFBundleExecutable raw -o - "$plist") != sparemill-desktop ]]; then
  echo 'Expected the native SpareMill desktop application.' >&2; exit 1
fi
desktop="$bundle/Contents/MacOS/sparemill-desktop"
lipo -verify_arch arm64 "$desktop"
lipo -verify_arch x86_64 "$desktop"
codesign --verify --deep --strict --all-architectures "$bundle"
if [[ -n $notary_profile || -n $application_identity ]]; then
  # Apple TN3127 defines this leaf OID for Developer ID Application certificates.
  if ! codesign --verify --strict --all-architectures \
    -R='anchor apple generic and certificate leaf[field.1.2.840.113635.100.6.1.13] exists' "$bundle"; then
    echo 'Supply a Developer ID Application-signed Runner ZIP, or build it with scripts/package.sh.' >&2; exit 1
  fi
  for arch in arm64 x86_64; do
    LC_ALL=C codesign --display --verbose=4 --architecture "$arch" "$bundle" 2> "$stage/runner-signature.txt"
    if ! grep -Eq '^CodeDirectory .*flags=0x[[:xdigit:]]+\(([^)]*,)?runtime(,[^)]*)?\)' "$stage/runner-signature.txt" ||
       ! grep -q '^Timestamp=' "$stage/runner-signature.txt"; then
      echo "Runner ($arch) needs hardened runtime and a secure signing timestamp." >&2; exit 1
    fi
  done
fi
pkgbuild --analyze --root "$stage/apps" "$stage/component.plist"
plutil -replace 0.BundleIsRelocatable -bool false "$stage/component.plist"
pkgbuild --root "$stage/apps" --install-location /Applications --ownership recommended \
  --component-plist "$stage/component.plist" --identifier dev.local-ci.runner.pkg \
  --version "$version" "$stage/components/Runner.pkg"

# Keep the original payload archives, install scripts, BOMs, receipt IDs and
# metadata byte-for-byte. productbuild expects standalone component packages.
(cd "$stage/raw" && xar -xf "$stage/vendor.pkg")
for part in multipass multipass_gui multipassd; do
  case "$part" in
    multipass) name=MultipassCLI ;;
    multipass_gui) name=MultipassGUI ;;
    multipassd) name=MultipassDaemon ;;
  esac
  (cd "$stage/raw/$vendor_archive-$part.pkg" && \
    xar -cf "$stage/components/$name.pkg" --compression none Bom PackageInfo Payload Scripts)
done
cp "$stage/raw/Resources/License.html" "$stage/resources/"
mkdir -p "$stage/resources/en.lproj" "$stage/resources/zh-Hans.lproj"
cat > "$stage/resources/en.lproj/Welcome.txt" <<'WELCOME'
This installer adds SpareMill Runner to Applications and installs the included Canonical Multipass runtime if needed. An administrator must authorize installation. Runner uses Multipass to create a temporary Ubuntu VM for each job. The first job needs internet access to download the image and GitHub Actions runner.

Upgrading from Local CI Runner? Pause new jobs, wait for the current job to finish, and quit the old app. SpareMill reuses your paired device and settings.
WELCOME
cat > "$stage/resources/zh-Hans.lproj/Welcome.txt" <<'WELCOME'
此安装包将在「应用程序」中安装余力共享端（SpareMill Runner）。需要时也会安装随包提供的 Canonical Multipass。请使用管理员账号授权安装。Multipass 为每个 CI 任务创建一台临时 Ubuntu 虚拟机。运行首个任务时需要联网获取镜像和 GitHub Actions Runner。

从 Local CI Runner 升级时，请先暂停接新任务，等当前任务结束后退出旧程序。余力会沿用这台设备的配对信息和资源设置。
WELCOME
cat > "$stage/resources/en.lproj/Conclusion.txt" <<'CONCLUSION'
Open SpareMill Runner in Applications. Paste the team invitation from your administrator and choose “Pair and start sharing” to share now, or “Pair only” to start later. If your computer was already paired, choose “Start sharing” when ready.
CONCLUSION
cat > "$stage/resources/zh-Hans.lproj/Conclusion.txt" <<'CONCLUSION'
在「应用程序」中打开余力共享端（SpareMill Runner）。粘贴管理员发来的团队邀请，选择「配对并开始共享」，也可以选择「仅配对」，以后再开始共享。此前已配对的电脑可以直接选择「开始共享」。
CONCLUSION
sign=()
if [[ -n $installer_identity ]]; then sign=(--sign "$installer_identity" --timestamp); fi
# macOS Bash 3.2 expands an empty array as an unset variable under nounset.
productbuild --distribution "$repo/scripts/macos/runner-distribution.xml" --version "$version" \
  --package-path "$stage/components" --resources "$stage/resources" \
  ${sign[@]+"${sign[@]}"} "$stage/SpareMillRunner.pkg"
if [[ -n $installer_identity ]]; then
  LC_ALL=C pkgutil --check-signature "$stage/SpareMillRunner.pkg" > "$stage/product-signature.txt"
  if ! grep -Eq '^[[:space:]]*1\. Developer ID Installer:' "$stage/product-signature.txt"; then
    echo 'The product archive requires a Developer ID Installer certificate.' >&2; exit 1
  fi
fi
if [[ -n $notary_profile ]]; then
  if ! xcrun notarytool submit "$stage/SpareMillRunner.pkg" --keychain-profile "$notary_profile" \
      --wait --output-format json > "$stage/notary.json"; then
    cat "$stage/notary.json" >&2
    exit 1
  fi
  if [[ $(plutil -extract status raw -o - "$stage/notary.json") != Accepted ]]; then
    cat "$stage/notary.json" >&2
    echo 'Apple did not accept this submission.' >&2; exit 1
  fi
  xcrun stapler staple "$stage/SpareMillRunner.pkg"
  xcrun stapler validate "$stage/SpareMillRunner.pkg"
  spctl --assess --type install --verbose=2 "$stage/SpareMillRunner.pkg"
fi
mv -f "$stage/SpareMillRunner.pkg" "$output"
printf 'Created %s\n' "$output"
