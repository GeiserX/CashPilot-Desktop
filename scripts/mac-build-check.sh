#!/usr/bin/env bash
# Check a built macOS app before it ships:
#
#   scripts/mac-build-check.sh <app bundle> <arch> <minimum macOS>
#   scripts/mac-build-check.sh build/bin/cashpilot-desktop.app x86_64 12.0
#
# The executable must hold only <arch> code (a file named for one chip must
# open on that chip). Its minimum macOS, read from LC_BUILD_VERSION (minos) or
# LC_VERSION_MIN_MACOSX (version), and the bundle's LSMinimumSystemVersion must
# both be <minimum macOS>. Go 1.26 needs macOS 12, so a lower minimum lets an
# older Mac open the app and crash at once.
set -euo pipefail

app="${1:?app bundle}"
want_arch="${2:?arch, e.g. arm64 or x86_64}"
want_min="${3:?minimum macOS, e.g. 12.0}"

# 12, 12.0 and 12.0.0 are the same version.
norm() { local v="$1"; while [[ "$v" == *.0 ]]; do v="${v%.0}"; done; printf '%s' "$v"; }

bin="$(find "$app/Contents/MacOS" -maxdepth 1 -type f | head -1)"
[ -n "$bin" ] || { echo "::error::no executable in $app/Contents/MacOS"; exit 1; }

file "$bin"
lipo -info "$bin"
build="$(vtool -show-build "$bin")"
printf '%s\n' "$build"

got_arch="$(lipo -archs "$bin")"
[ "$got_arch" = "$want_arch" ] \
  || { echo "::error::$bin is built for '$got_arch', want '$want_arch'"; exit 1; }

got_min="$(awk '$1 == "minos" || $1 == "version" { print $2; exit }' <<<"$build")"
[ "$(norm "$got_min")" = "$(norm "$want_min")" ] \
  || { echo "::error::$bin needs macOS '$got_min' or newer, want '$want_min'"; exit 1; }

plist_min="$(/usr/libexec/PlistBuddy -c 'Print :LSMinimumSystemVersion' "$app/Contents/Info.plist")"
[ "$(norm "$plist_min")" = "$(norm "$want_min")" ] \
  || { echo "::error::$app says LSMinimumSystemVersion '$plist_min', want '$want_min'"; exit 1; }

echo "ok: $want_arch, macOS $got_min or newer, LSMinimumSystemVersion $plist_min"
