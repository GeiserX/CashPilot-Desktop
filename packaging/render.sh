#!/usr/bin/env bash
# Point the winget, Homebrew and AUR packages at a published release.
#
#   packaging/render.sh vX.Y.Z
#
# Downloads the release assets the packages install and the tagged icon, checks each
# asset against the release's SHA256SUMS and the file names the packages rely on are
# inside the archives, then writes the version and the sha256 of each asset into
# packaging/. Run it before copying a package to its store.
#
# Dry run, before a release exists:
#
#   CASHPILOT_RENDER_ASSETS=/path/to/assets packaging/render.sh vX.Y.Z
#
# reads the assets, SHA256SUMS and appicon.png from that folder instead of GitHub.
# Run it on a copy of packaging/ (it rewrites the files next to it), and never commit
# what it writes from fake assets.
set -euo pipefail

tag="${1:-}"
if [[ ! "$tag" =~ ^v([0-9]+\.[0-9]+\.[0-9]+)$ ]]; then
  echo "usage: $0 vX.Y.Z" >&2
  exit 2
fi
ver="${BASH_REMATCH[1]}"

here="$(cd "$(dirname "$0")" && pwd)"
repo="GeiserX/CashPilot-Desktop"
base="https://github.com/$repo/releases/download/$tag"
aur="$here/aur/cashpilot-desktop-bin"
cask="$here/homebrew/cashpilot-desktop.rb"
winget_root="$here/winget/GeiserX.CashPilotDesktop"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}

local_assets="${CASHPILOT_RENDER_ASSETS:-}"
if [ -n "$local_assets" ]; then
  echo "LOCAL ASSETS from $local_assets: a dry run, not $tag as published. Do not commit what this writes." >&2
fi

# fetch NAME DEST: the release asset NAME (or the icon, NAME appicon.png) into $tmp/DEST.
# A missing file stops the render and names it.
fetch() {
  if [ -n "$local_assets" ]; then
    cp "$local_assets/$1" "$tmp/$2" 2>/dev/null \
      || { echo "$1 is not in $local_assets" >&2; exit 1; }
    return
  fi
  local url="$base/$1"
  if [ "$1" = appicon.png ]; then url="https://raw.githubusercontent.com/$repo/$tag/build/appicon.png"; fi
  curl -fsSL --retry 3 -o "$tmp/$2" "$url" \
    || { echo "$tag has no $1. The packages need every one of these files, so render a release that has it (the Intel Mac zip arrived after v2.3.0)." >&2; exit 1; }
}

fetch SHA256SUMS sums
fetch CashPilot-Desktop-darwin-arm64.zip mac.zip
fetch CashPilot-Desktop-darwin-amd64.zip mac-intel.zip
fetch CashPilot-Desktop-linux-amd64.tar.gz linux.tar.gz
# winget installs the NSIS installer (InstallerType nullsoft), not the portable exe.
fetch CashPilot-Desktop-windows-amd64-setup.exe windows-setup.exe
fetch appicon.png icon.png

# Each installed asset must be the file the release workflow built and listed in
# SHA256SUMS, matched by its exact name.
for pair in CashPilot-Desktop-darwin-arm64.zip:mac.zip CashPilot-Desktop-darwin-amd64.zip:mac-intel.zip \
            CashPilot-Desktop-linux-amd64.tar.gz:linux.tar.gz CashPilot-Desktop-windows-amd64-setup.exe:windows-setup.exe; do
  name="${pair%%:*}"
  want="$(awk -v n="$name" '{f=$2; sub(/^\*/, "", f)} f == n {print tolower($1); exit}' "$tmp/sums")"
  [ -n "$want" ] || { echo "$name is not in SHA256SUMS" >&2; exit 1; }
  got="$(sha256 "$tmp/${pair#*:}")"
  [ "$got" = "$want" ] || { echo "$name sha256 $got != SHA256SUMS $want" >&2; exit 1; }
done

# The cask installs "cashpilot-desktop.app" and the PKGBUILD installs the file
# "CashPilot Desktop"; refuse to render if a release renamed either.
# (Listings go through a variable: `grep -q` on a pipe can SIGPIPE the lister,
# which pipefail then reports as a missing file.)
for zip in mac.zip mac-intel.zip; do
  mac_list="$(unzip -Z1 "$tmp/$zip")"
  grep -qx 'cashpilot-desktop.app/' <<<"$mac_list" \
    || { echo "darwin zip $zip has no cashpilot-desktop.app/ at its root" >&2; exit 1; }
done
linux_list="$(tar -tzf "$tmp/linux.tar.gz")"
grep -qx 'CashPilot Desktop' <<<"$linux_list" \
  || { echo "linux tarball has no 'CashPilot Desktop' file" >&2; exit 1; }

mac_sha="$(sha256 "$tmp/mac.zip")"
mac_intel_sha="$(sha256 "$tmp/mac-intel.zip")"
linux_sha="$(sha256 "$tmp/linux.tar.gz")"
win_sha="$(sha256 "$tmp/windows-setup.exe" | tr 'a-f' 'A-F')"
icon_sha="$(sha256 "$tmp/icon.png")"
desktop_sha="$(sha256 "$aur/cashpilot-desktop.desktop")"

# The all-zero placeholder must never ship: Homebrew would refuse every download.
zero="0000000000000000000000000000000000000000000000000000000000000000"
for sha in "$mac_sha" "$mac_intel_sha" "$linux_sha" "$win_sha" "$icon_sha" "$desktop_sha"; do
  [ "$sha" != "$zero" ] || { echo "a checksum came out as all zeros; refusing to write it" >&2; exit 1; }
done

# Homebrew cask: one sha256 per Mac chip.
V="$ver" A="$mac_sha" I="$mac_intel_sha" perl -pi -e '
  s/^  version ".*"/  version "$ENV{V}"/;
  s/^(  sha256 arm: +)".*"/$1"$ENV{A}"/;
  s/^( +intel: )".*"/$1"$ENV{I}"/;
' "$cask"

# AUR PKGBUILD: new version starts at pkgrel 1.
V="$ver" A="$linux_sha" B="$icon_sha" C="$desktop_sha" perl -0pi -e '
  s/^pkgver=.*$/pkgver=$ENV{V}/m;
  s/^pkgrel=.*$/pkgrel=1/m;
  s/^sha256sums=\(.*?\)/sha256sums=(\x27$ENV{A}\x27\n            \x27$ENV{B}\x27\n            \x27$ENV{C}\x27)/ms;
' "$aur/PKGBUILD"

# AUR .SRCINFO, in the layout `makepkg --printsrcinfo` writes, read from the PKGBUILD
# itself so the two cannot disagree.
(
  cd "$aur"
  # shellcheck disable=SC1091
  source ./PKGBUILD
  {
    printf 'pkgbase = %s\n' "$pkgname"
    printf '\tpkgdesc = %s\n' "$pkgdesc"
    printf '\tpkgver = %s\n' "$pkgver"
    printf '\tpkgrel = %s\n' "$pkgrel"
    printf '\turl = %s\n' "$url"
    for v in "${arch[@]}"; do printf '\tarch = %s\n' "$v"; done
    for v in "${license[@]}"; do printf '\tlicense = %s\n' "$v"; done
    for v in "${depends[@]}"; do printf '\tdepends = %s\n' "$v"; done
    for v in "${optdepends[@]}"; do printf '\toptdepends = %s\n' "$v"; done
    for v in "${provides[@]}"; do printf '\tprovides = %s\n' "$v"; done
    for v in "${conflicts[@]}"; do printf '\tconflicts = %s\n' "$v"; done
    for v in "${options[@]}"; do printf '\toptions = %s\n' "$v"; done
    for v in "${source[@]}"; do printf '\tsource = %s\n' "$v"; done
    for v in "${sha256sums[@]}"; do printf '\tsha256sums = %s\n' "$v"; done
    printf '\npkgname = %s\n' "$pkgname"
  } > .SRCINFO
)

# winget: one directory per version, as in winget-pkgs.
old_dir="$(find "$winget_root" -mindepth 1 -maxdepth 1 -type d | head -1)"
new_dir="$winget_root/$ver"
if [ "$old_dir" != "$new_dir" ]; then
  mv "$old_dir" "$new_dir"
fi
V="$ver" T="$tag" S="$win_sha" perl -pi -e '
  s/^PackageVersion: .*/PackageVersion: $ENV{V}/;
  s{^(  InstallerUrl: https://github.com/GeiserX/CashPilot-Desktop/releases/download/)v[^/]+/}{$1$ENV{T}/};
  s/^(  InstallerSha256: ).*/$1$ENV{S}/;
  s{^(ReleaseNotesUrl: https://github.com/GeiserX/CashPilot-Desktop/releases/tag/).*}{$1$ENV{T}};
' "$new_dir"/*.yaml

echo "Rendered $tag:"
echo "  darwin-arm64.zip     $mac_sha"
echo "  darwin-amd64.zip     $mac_intel_sha"
echo "  linux-amd64.tar.gz   $linux_sha"
echo "  windows-amd64-setup.exe $win_sha"
echo "  appicon.png          $icon_sha"
