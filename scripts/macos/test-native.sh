#!/bin/bash
# Run model checks without opening an app, using a profile or contacting GitHub.
set -euo pipefail
cd "$(dirname "$0")"
scratch=$(mktemp -d "${TMPDIR:-/tmp}/sparemill-native.XXXXXXXX")
trap 'rm -rf "$scratch"' EXIT
for role in Runner Coordinator; do
    flag=SPAREMILL_RUNNER
    if [[ "$role" == Coordinator ]]; then flag=SPAREMILL_COORDINATOR; fi
    # Keep the UI implementation private. The temporary test compilation unit
    # can exercise file-private model types without changing app visibility.
    source="$scratch/Native$role.swift"
    cat "Native$role.swift" "tests/${role}Checks.swift" > "$source"
    xcrun swiftc -swift-version 5 -parse-as-library -D "$flag" \
        -target "$(uname -m)-apple-macos14.0" NativePanel.swift DesktopPolicy.swift "$source" -o "$scratch/$role"
    "$scratch/$role"
done
