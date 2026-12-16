# App stores and package managers

Today CashPilotClub Desktop is installed by downloading it from the latest release:
https://github.com/GeiserX/CashPilot-Desktop/releases/latest

The `packaging/` directory holds ready packages for three package managers. None of them is published yet.

| Channel | Platform | Package | Install command once published |
|---|---|---|---|
| winget | Windows x64 | `packaging/winget/GeiserX.CashPilotDesktop/<version>/` | `winget install GeiserX.CashPilotDesktop` |
| Homebrew, own tap | macOS 12 or newer, Apple silicon and Intel | `packaging/homebrew/cashpilot-desktop.rb` | `brew install --cask geiserx/cashpilot/cashpilot-desktop` |
| AUR | Arch Linux x86_64 | `packaging/aur/cashpilot-desktop-bin/` | `yay -S cashpilot-desktop-bin` |

Each package installs the same binary the release publishes. Nothing is rebuilt.

- winget installs CashPilotClub Desktop for Windows with its installer, `CashPilot-Desktop-windows-amd64-setup.exe` (InstallerType `nullsoft`, Scope `user`), so `winget uninstall GeiserX.CashPilotDesktop` runs the same uninstaller as Settings > Apps. The installer is not code-signed yet, so the winget-pkgs checks may hold it for manual review. The checked-in manifest gets the installer's sha256 from `render.sh` at the next release; the one in the file today is a placeholder.
- The Homebrew cask installs the signed and notarized `cashpilot-desktop.app`, from the Apple silicon zip or the Intel zip to match the Mac. The Intel sha256 in the file today is a placeholder of zeros, because no release has an Intel zip yet; `render.sh` writes the real one at the next release, and it refuses to write a checksum of all zeros. An upgrade leaves the background helper (`cloud.cashpilot.desktop.helper`) running. Homebrew runs a cask's uninstall step on every upgrade, so the helper is only in the cask's zap step. `brew uninstall --zap` unloads the helper and deletes its LaunchAgent. It also removes the app data, the caches, the preferences, the WebKit data, and the Secure VM's disk and restore image in `~/.tart` (when `TART_HOME` is not set). Keychain entries and the earner containers stay. A plain `brew uninstall` leaves the helper's LaunchAgent, so turn the helper off in Settings first. The cask's caveat says so. The Secure VM's system files in `/Library` are removed from the app's Security page, not by Homebrew.
- The AUR package installs the Linux binary as `/usr/bin/cashpilot-desktop`, with a menu entry and the icon. Docker or Podman are optional dependencies, because either one works.

Docker Desktop or Podman is not installed by any of these packages. The setup wizard detects it and explains what to install.

## Refreshing the packages for a release

```bash
packaging/render.sh vX.Y.Z
go test ./packaging/
```

The tag must be a release with both Mac zips. Releases from before the Intel build (v2.3.0 and older) have no `CashPilot-Desktop-darwin-amd64.zip`, and `render.sh` stops and names the missing file.

`render.sh` downloads the release's `SHA256SUMS`, the four release assets the packages install (the two macOS zips, the Linux tarball and the Windows installer) and the icon at that tag. Before it writes anything, it checks:

- each of the four assets is listed in `SHA256SUMS` under its exact name, with the same sha256, so a package can only point at a file the release workflow built;
- each zip holds `cashpilot-desktop.app` and the tarball holds `CashPilot Desktop`;
- no checksum is all zeros (the cask's Intel placeholder must never ship).

It then writes the version and the sha256 of each file into all three packages, renames the winget version directory and regenerates the AUR `.SRCINFO`. A missing file or a failed check stops it with a message that names the file.

`go test ./packaging/` checks that every package downloads an asset name that `.github/workflows/desktop-release.yml` really publishes, that all packages name the same version, that every checksum is a well-formed sha256 and that the AUR `.SRCINFO` matches the `PKGBUILD`. It also runs `render.sh` itself on a copy of `packaging/` against a fake next release (both Mac zips, the tarball, the installer, the portable exe and `SHA256SUMS`), and checks that it refuses a release with a missing Intel zip, a renamed app or binary, an asset left out of `SHA256SUMS` or a wrong digest.

### Dry run before a release exists

`CASHPILOT_RENDER_ASSETS=<folder>` makes `render.sh` read `SHA256SUMS`, the assets and `appicon.png` from that folder instead of GitHub. It prints `LOCAL ASSETS from <folder>` first, so a fake render cannot pass for a real one. Run it on a copy, because it rewrites the files next to it:

```bash
tmp=$(mktemp -d)
cp -R packaging "$tmp/p"
CASHPILOT_RENDER_ASSETS=/path/to/assets bash "$tmp/p/render.sh" v9.8.7
diff -r packaging "$tmp/p"   # only versions, URLs and checksums change
```

Never commit what a dry run writes.

## Publishing, after the next release (Sergio)

Nothing here is published yet, and each step needs an account or a machine only Sergio has. Do them in this order once a release with both Mac zips exists:

1. **Render and commit.** `packaging/render.sh vX.Y.Z && go test ./packaging/`, then commit the result through a pull request. `packaging/` is in Auto Tag's list of paths, so on a day Auto Tag is on, this merge also counts toward the next daily release.
2. **Homebrew (own tap).**
   1. Create the public repository `GeiserX/homebrew-cashpilot` and copy the cask to `Casks/cashpilot-desktop.rb`.
   2. `brew tap geiserx/cashpilot`, then `brew audit --cask --strict --online geiserx/cashpilot/cashpilot-desktop` and `brew style geiserx/cashpilot`.
   3. `brew install --cask geiserx/cashpilot/cashpilot-desktop` on an Apple silicon Mac and on an Intel Mac. Open the app on each.
   4. Upgrade with the helper on. Uninstall, then install an older version built from this cask: the same file with an older `version` and its sha256, not a cask from before this fix, because an upgrade runs the installed cask's uninstall step. Turn on the background helper in Settings and run `brew upgrade --cask cashpilot-desktop`. The helper must still run (`launchctl list | grep cloud.cashpilot` still shows it).
   5. `brew uninstall --zap --cask cashpilot-desktop` must remove the LaunchAgent (`launchctl list | grep cloud.cashpilot` shows nothing).
3. **winget.**
   1. On Windows: `winget validate --manifest <dir>`, then `winget settings --enable LocalManifestFiles` and `winget install --manifest <dir>`. `winget uninstall GeiserX.CashPilotDesktop` must run the NSIS uninstaller.
   2. Submit with `wingetcreate submit --token <a GitHub token> <dir>`, or fork https://github.com/microsoft/winget-pkgs, add `manifests/g/GeiserX/CashPilotDesktop/<version>/` and open a pull request.
   3. The installer is not code-signed yet, so the review may hold it for a person to check.
4. **AUR.**
   1. Create an account on https://aur.archlinux.org and add an SSH public key under My Account.
   2. Add `Host aur.archlinux.org`, `User aur` and `IdentityFile <that key>` to `~/.ssh/config`.
   3. `git clone ssh://aur@aur.archlinux.org/cashpilot-desktop-bin.git` (an empty clone creates the package), then copy in `PKGBUILD`, `.SRCINFO` and `cashpilot-desktop.desktop`.
   4. On Arch: `makepkg --printsrcinfo | diff - .SRCINFO`, `namcap PKGBUILD`, then `makepkg -si` and open the app.
   5. `git commit` and `git push origin master`.

The store listings say "CashPilotClub Desktop". The identifiers stay as they are, because every existing install and the stores key on them: the cask token `cashpilot-desktop`, the app bundle `cashpilot-desktop.app`, the winget `PackageIdentifier` `GeiserX.CashPilotDesktop` and `ProductCode` `CashPilotDesktop` (the Windows uninstall key), and the AUR `pkgname` `cashpilot-desktop-bin`. The installed app still names itself "CashPilot Desktop" until the app itself is renamed.

## Channels we do not offer

- **Mac App Store.** Apps there must run in the App Sandbox. CashPilotClub Desktop talks to the Docker socket outside its container, downloads and runs the native earner binaries, and installs a LaunchAgent. App Review Guidelines 2.4.5 and 2.5.2 rule out all three: https://developer.apple.com/app-store/review/guidelines/
- **Official Homebrew cask.** A self-submitted cask must clear Homebrew's notability bar (at least 90 forks, 90 watchers or 225 stars), far above where this repository is: https://github.com/Homebrew/brew/blob/main/docs/Package-Acceptance-Policy.md
- **Microsoft Store.** Every executable must be signed by a trusted certificate authority (policy 10.2.9), and ours is not signed yet: https://learn.microsoft.com/en-us/windows/apps/publish/store-policies
- **Flathub.** Apps must build from source with no network access during the build, and must ask for the minimum permissions. CashPilotClub Desktop needs the Docker socket and host services, which give it the same power as host root: https://docs.flathub.org/docs/for-app-authors/requirements
- **Snap.** The `docker` interface is reserved, and classic confinement needs manual approval.

Packages also exist only for Macs (Homebrew), Windows x64 (winget) and x86_64 Linux (AUR). The release also makes Arm64 builds for Windows and Linux, but `render.sh` renders each package from a published release, and none had those files yet when they were added. The winget manifest can take an arm64 installer, and the AUR package an aarch64 source, once a release has them.
