# Getting started

CashPilotClub Desktop is a local-first, cross-platform desktop application for deploying and monitoring passive-income and DePIN services. Instead of running CashPilotClub as a Docker container and accessing it via browser, CashPilotClub Desktop bundles everything into a single installable app with system tray integration and a guided setup wizard.

It runs in one of two modes, and the first run asks which:

- **Run everything here** -- this computer collects your earnings, shows the dashboard and runs its earning apps. No CashPilotClub server is needed. Pick this if you do not run CashPilotClub anywhere else.
- **Join my CashPilotClub** -- this computer runs earning apps for a CashPilotClub server you already have, and that server collects and shows the earnings. Pick this if you already run the CashPilotClub dashboard on a server or another computer.

Built with [Wails](https://wails.io) (Go + vanilla TypeScript) for a lightweight, cross-platform experience with native performance.

## Download

For a new install, get the newest version from the [CashPilot releases page](https://github.com/GeiserX/CashPilot/releases). This page describes 2.x, and its last release stays at https://github.com/GeiserX/CashPilot-Desktop/releases/latest

| Download | File | How to open it |
|----------|------|-------|
| **CashPilotClub Desktop for Windows**, installer (x64) | `CashPilot-Desktop-windows-amd64-setup.exe` | Run it. It installs into your own account, with no admin prompt, and adds a Start menu shortcut, a desktop shortcut and an entry in Settings > Apps > Installed apps. It is not code-signed yet, so SmartScreen may warn: click More info, then Run anyway. Smart App Control may block it if Microsoft's cloud check cannot confirm it is safe. It has no exception for one app ([what you can do then](secure-vm.md#the-windows-download-is-not-code-signed)) |
| **CashPilotClub Desktop for Windows**, portable (x64) | `CashPilot-Desktop-windows-amd64.exe` | The app itself; run it from any folder. It installs nothing and has no uninstaller. The same SmartScreen warning applies |
| **CashPilotClub Desktop for Windows**, installer and portable (Arm) | `CashPilot-Desktop-windows-arm64-setup.exe` and `CashPilot-Desktop-windows-arm64.exe`, from 4.0.0 on, on the [CashPilot releases page](https://github.com/GeiserX/CashPilot/releases) | The same two files for a Windows PC with an Arm processor, such as Snapdragon. Settings > System > About shows **System type**: x64-based processor or ARM-based processor. Each installer installs only on its own kind of PC. The Secure VM needs an x64 PC, so the Arm build does not offer it |
| **CashPilotClub Desktop for macOS** (Apple silicon, M1 or newer, macOS 12 or newer) | `CashPilot-Desktop-darwin-arm64.zip` | Open the zip file, then drag the app to Applications and open it there, as the release notes say. In v2.3.0, Finder shows the app as `cashpilot-desktop`. It is signed and notarized, so Gatekeeper lets it open; macOS only asks once to confirm an app downloaded from the internet |
| **CashPilotClub Desktop for macOS** (Intel, macOS 12 or newer) | `CashPilot-Desktop-darwin-amd64.zip`, from 4.0.0 on, on the [CashPilot releases page](https://github.com/GeiserX/CashPilot/releases) | The same app for a Mac with an Intel processor, opened the same way. No 2.x release has an Intel build. Apple menu > About This Mac shows **Chip** on Apple silicon and **Processor** on Intel. The Secure VM needs Apple silicon, so the Intel build does not offer it |
| **CashPilotClub Desktop for Linux** (x64) | `CashPilot-Desktop-linux-amd64.tar.gz` | Extract it and run `CashPilot Desktop`; it needs GTK 3 and WebKitGTK 4.1 |
| **CashPilotClub Desktop for Linux** (Arm64) | `CashPilot-Desktop-linux-arm64.tar.gz`, from 4.0.0 on, on the [CashPilot releases page](https://github.com/GeiserX/CashPilot/releases) | The same, for a 64-bit Arm computer: `uname -m` says `aarch64`. The Secure VM needs an x86_64 computer, so the Arm64 build does not offer it |

### Windows: installer or portable

Both copies keep their data in the same folder, `%APPDATA%\CashPilot Desktop`. So you can move from the portable exe to the installer, or back, and keep your settings, earnings history and saved logins.

The background helper (Settings > Background Earning) starts the copy you opened last. When you open the installed app after the portable exe, the helper moves to the installed app, and the other way round. You can delete the portable exe once you have opened the installed app.

### Uninstall on Windows

Open Settings > Apps > Installed apps, find CashPilotClub Desktop (named CashPilot Desktop if you installed it before the rename) and click Uninstall. The uninstaller always removes the app, its shortcuts, its entry in Installed apps, the background helper's scheduled task and the reminder that reopens the Docker setup after a restart. It asks about two more things, and both start unticked:

- **Stop and remove the earning apps CashPilotClub Desktop started.** This removes only the containers CashPilotClub Desktop made, and its native earning apps with their Windows Firewall rules. It never touches other containers, such as those of a CashPilotClub worker. Docker volumes stay. Unticked, the containers keep running in Docker.
- **Delete my CashPilotClub data.** This deletes the settings, the earnings database, the logs and the saved logins, with their keys in the Windows Credential Manager. Unticked, they stay, and a new install or the portable exe finds them again.

The uninstaller does not remove the Secure VM (Windows 11 Pro); it says so when one exists. For a silent uninstall, run `uninstall.exe /S` from the install folder, `%LOCALAPPDATA%\Programs\CashPilot Desktop`. Add `/REMOVEEARNERS` and `/DELETEDATA` to answer yes to the two questions.

The portable exe has no uninstaller. To remove it, turn off Background Earning in Settings, then delete the exe.

## System requirements

| Requirement | Minimum |
|-------------|---------|
| **Docker** | Docker Desktop (macOS/Windows) or Docker Engine / Podman (Linux) |
| **RAM** | 4 GB (8 GB recommended for multiple services) |
| **Disk** | 2 GB free (more for service containers) |
| **Network** | Residential IP recommended for most services |

## Quick start

1. **Download and open** CashPilotClub Desktop for your platform (table above)
2. **Choose how it runs** -- after Welcome, pick Run everything here, or Join my CashPilotClub
3. **If you join** -- on your CashPilotClub, open Fleet, then Add a box, press Reveal API Key, then Copy, and paste the block into the app (or type the address and key). The app sends one heartbeat and saves the link only if your CashPilotClub accepts it. The computer then appears on your CashPilotClub's Fleet page
4. **Set up the runtime** -- the setup wizard detects Docker/Podman and guides you through installation if needed. On Windows it shows a checklist of what Docker Desktop needs ([Windows setup](windows-setup.md))
5. **Start earning** -- browse the service catalog, deploy containers, and monitor earnings from the system tray

## CashPilotClub Desktop vs Web

| Feature | Desktop App | Web (Docker) |
|---------|:-----------:|:------------:|
| Installation | Download and open the app | `docker compose up -d` |
| Docker management | Built-in (auto-detects, guides install) | Requires Docker pre-installed |
| System tray integration | macOS only | No |
| Auto-updates | Planned | Manual image pull |
| Background operation | Native OS service | Container must stay running |
| Fleet management | **Yes** | **Yes** |
| Earnings dashboard | **Yes** | **Yes** |
| Target audience | End users, non-technical | Self-hosters, sysadmins |
| Resource usage | ~80 MB RAM | ~80 MB RAM (container only) |
