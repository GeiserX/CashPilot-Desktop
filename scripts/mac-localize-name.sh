#!/usr/bin/env bash
# Give a built macOS app its localized display name:
#
#   scripts/mac-localize-name.sh <app bundle>
#   scripts/mac-localize-name.sh build/bin/cashpilot-desktop.app
#
# The bundle file is cashpilot-desktop.app, and Finder, the Dock, Launchpad and
# Spotlight show a bundle's file name unless Info.plist sets
# LSHasLocalizedDisplayName and the bundle holds an InfoPlist.strings with
# CFBundleDisplayName. Wails copies only the binary, Info.plist and the icons,
# so this copies build/darwin/InfoPlist.strings into Base.lproj, en.lproj and
# the .lproj of every language Info.plist lists. Run it before codesign, so the
# signature covers the files. scripts/mac-build-check.sh checks the result.
set -euo pipefail

app="${1:?app bundle}"
here="$(cd "$(dirname "$0")/.." && pwd)"
strings="$here/build/darwin/InfoPlist.strings"
plist="$app/Contents/Info.plist"
[ -f "$strings" ] || { echo "::error::$strings is missing"; exit 1; }
[ -f "$plist" ] || { echo "::error::$plist is missing"; exit 1; }
plutil -lint "$strings" >/dev/null

langs="Base en"
i=0
while lang="$(/usr/libexec/PlistBuddy -c "Print :CFBundleLocalizations:$i" "$plist" 2>/dev/null)"; do
  langs="$langs $lang"
  i=$((i + 1))
done

for lang in $langs; do
  mkdir -p "$app/Contents/Resources/$lang.lproj"
  cp "$strings" "$app/Contents/Resources/$lang.lproj/InfoPlist.strings"
done
echo "InfoPlist.strings added for: $langs"
