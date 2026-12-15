#!/usr/bin/env bash
# Sign only finished ZIPs. The private key stays with the release publisher.
set -euo pipefail
tools=${1:?Usage: sign-update-feeds.sh sparkle-tools release-dir version public-key}
dist=${2:?Missing release directory}
version=${3:?Missing version}
public_key=${4:?Missing expected public key}
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
account=${SPAREMILL_UPDATE_ACCOUNT:-sparemill-release-v1}
if [[ -n ${SPAREMILL_UPDATE_PRIVATE_KEY_FILE:-} ]]; then
  key=(--ed-key-file "$SPAREMILL_UPDATE_PRIVATE_KEY_FILE")
else
  actual=$("$tools/generate_keys" --account "$account" -p)
  if [[ $actual != "$public_key" ]]; then
    echo "The selected release account does not match the public key in these apps." >&2
    exit 1
  fi
  key=(--account "$account")
fi

for role in runner coordinator; do
  asset="sparemill-$role-macos-universal.zip"
  case "$role" in runner) title=Runner ;; coordinator) title=Coordinator ;; esac
  minimum_system=$(unzip -p "$dist/$asset" "SpareMill $title.app/Contents/Info.plist" | plutil -extract LSMinimumSystemVersion raw -o - -)
  [[ $minimum_system =~ ^[0-9]+([.][0-9]+){1,2}$ ]]
  signature=$("$tools/sign_update" "${key[@]}" -p "$dist/$asset")
  # Verify the pinned public key as well, including builds signed from an offline key file.
  /usr/bin/swift - "$dist/$asset" "$signature" "$public_key" <<'SWIFT'
import CryptoKit
import Foundation
guard let signature = Data(base64Encoded: CommandLine.arguments[2]),
      let pk = Data(base64Encoded: CommandLine.arguments[3]) else { exit(1) }
let key = try Curve25519.Signing.PublicKey(rawRepresentation: pk)
let archive = try Data(contentsOf: URL(fileURLWithPath: CommandLine.arguments[1]), options: .mappedIfSafe)
guard key.isValidSignature(signature, for: archive) else { exit(1) }
SWIFT
  length=$(stat -f %z "$dist/$asset")
  feed="$dist/appcast-$role.xml"
  cat > "$feed" <<XML
<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:sparkle="http://www.andymatuschak.org/xml-namespaces/sparkle">
  <channel><title>SpareMill $title</title>
    <item><title>SpareMill $title $version</title>
      <sparkle:version>$version</sparkle:version>
      <sparkle:shortVersionString>$version</sparkle:shortVersionString>
      <sparkle:minimumSystemVersion>$minimum_system</sparkle:minimumSystemVersion>
      <enclosure url="$asset" length="$length" type="application/octet-stream" sparkle:edSignature="$signature"/>
    </item>
  </channel>
</rss>
XML
  "$tools/sign_update" "${key[@]}" "$feed"
  "$tools/sign_update" "${key[@]}" --verify "$feed"
done
