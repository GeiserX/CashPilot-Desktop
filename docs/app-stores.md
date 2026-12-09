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
- The Homebrew cask installs the signed and notarized `cashpilot-desktop.app`, from the Apple silicon zip or the Intel zip to match the Mac. The Intel sha256 in the file today is a placeholder of zeros, because no release has an Intel zip yet; `render.sh` writes the real one at the next release. `brew uninstall` also unloads the background helper (`cloud.cashpilot.desktop.helper`) and deletes its LaunchAgent, so it does not start again at login. `brew uninstall --zap` also removes the app data, the preferences and the WebKit data.
- The AUR package installs the Linux binary as `/usr/bin/cashpilot-desktop`, with a menu entry and the icon. Docker or Podman are optional dependencies, because either one works.

Docker Desktop or Podman is not installed by any of these packages. The setup wizard detects it and explains what to install.

## Refreshing the packages for a release

```bash
packaging/render.sh vX.Y.Z
go test ./packaging/
```

The tag must be a release with both Mac zips. Releases from before the Intel build have no `CashPilot-Desktop-darwin-amd64.zip`, and `render.sh` stops with a message that says so.

`render.sh` downloads the four release assets the packages install (the two macOS zips, the Linux tarball and the Windows installer) and the icon at that tag. It checks that each zip holds `cashpilot-desktop.app` and the tarball holds `CashPilotClub Desktop`. It then writes the version and the sha256 of each file into all three packages, renames the winget version directory and regenerates the AUR `.SRCINFO`.

`go test ./packaging/` checks three things. Every package downloads an asset name that `.github/workflows/desktop-release.yml` really publishes. All packages name the same version. Every checksum is a well-formed sha256, and the AUR `.SRCINFO` matches the `PKGBUILD`.

Then copy each package to its store:

- winget: the version directory goes to `manifests/g/GeiserX/CashPilotDesktop/<version>/` in https://github.com/microsoft/winget-pkgs, as a pull request. Run `winget validate --manifest <dir>` on Windows first.
- Homebrew: `cashpilot-desktop.rb` goes to `Casks/` in the tap repository. The install command above assumes a tap named `GeiserX/homebrew-cashpilot`, which does not exist yet.
- AUR: `PKGBUILD`, `.SRCINFO` and `cashpilot-desktop.desktop` go to the `cashpilot-desktop-bin` AUR git repository.

## Channels we do not offer

- **Mac App Store.** Apps there must run in the App Sandbox. CashPilotClub Desktop talks to the Docker socket outside its container, downloads and runs the native earner binaries, and installs a LaunchAgent. App Review Guidelines 2.4.5 and 2.5.2 rule out all three: https://developer.apple.com/app-store/review/guidelines/
- **Official Homebrew cask.** A self-submitted cask must clear Homebrew's notability bar (at least 90 forks, 90 watchers or 225 stars), far above where this repository is: https://github.com/Homebrew/brew/blob/main/docs/Package-Acceptance-Policy.md
- **Microsoft Store.** Every executable must be signed by a trusted certificate authority (policy 10.2.9), and ours is not signed yet: https://learn.microsoft.com/en-us/windows/apps/publish/store-policies
- **Flathub.** Apps must build from source with no network access during the build, and must ask for the minimum permissions. CashPilotClub Desktop needs the Docker socket and host services, which give it the same power as host root: https://docs.flathub.org/docs/for-app-authors/requirements
- **Snap.** The `docker` interface is reserved, and classic confinement needs manual approval.

Packages also exist only for Macs (Homebrew), Windows x64 (winget) and x86_64 Linux (AUR), because those are the only builds the release makes.
