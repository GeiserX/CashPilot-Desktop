# Secure VM on Windows

The Secure VM is a separate Windows 11 PC inside your PC, for earners that run only as desktop apps. A network fence keeps it off your files, your home network and the logins CashPilotClub keeps. CashPilotClub proves the fence before the VM goes online, and a guard keeps it cut off when the fence changes.

**Not in any 2.x release.** This page describes code that no release from this repository has: in v2.3.0, the last one, the Security page has no Secure VM on Windows. The desktop app moved to [GeiserX/CashPilot](https://github.com/GeiserX/CashPilot), and its version 4.0.0 [does not have the Secure VM yet](https://github.com/GeiserX/CashPilot/blob/main/UPGRADING.md#what-the-desktop-app-cannot-do-yet). To hear about new versions, choose **Watch > Custom > Releases** there.

It is opt-in. Open **Security** in CashPilotClub Desktop. Install, Verify and Remove are one click each, and each one shows one Windows permission prompt.

This page is about Windows. On a Mac, the Secure VM is released: it shipped in v2.1.0. On a Mac with Apple silicon, macOS 26 or newer and 16 GB of memory installed, the same **Security** page installs a macOS VM instead. Install needs about 65 GB of free disk (60 GiB), which includes the 20 GB macOS download; after that the VM's disk grows as it fills, up to 80 GB. It asks for the administrator password once. CashPilotClub proves the fence before the VM goes online, and a guard checks it at every start of the Mac, after sleep and every minute, and cuts the VM off the network on any change. An Intel Mac has no Secure VM.

## What it needs

- Windows 11 Pro, Pro for Workstations, Education or Enterprise, on an Intel or AMD PC. Windows 11 Home has no Hyper-V, and the Security page says so.
- Hyper-V turned on, in Windows Features.
- Enhanced Session Mode Policy off, in Hyper-V Settings. It is a setting for the whole PC: your other VMs lose clipboard and drive sharing in their windows. Setup stops and says so while it is on.
- At least 12 GB of installed RAM, and free space on `C:` for the VM's disk, which can grow to 128 GB. The VM uses 6 GB of memory and two processor cores while it runs.
- A Windows 11 ISO and a Windows 11 licence for the VM. The VM is a separate Windows install, so the key of this PC does not cover it. A Home or a Pro retail key works, and it moves to a rebuilt VM. Very cheap keys from marketplaces often stop working later.
- No other Hyper-V NAT on the PC whose address range overlaps the VM's, and an internet route that does not go through a VPN or a Tailscale exit node. Setup checks both and stops with the reason.

Before you buy a licence for it, compare the cost with what the VM can earn. Count two costs: the Windows 11 licence for the VM, and, if this PC runs Windows 11 Home, the upgrade of this PC to Pro, which Hyper-V needs. We do not list prices: Microsoft sets them per country and changes them. The Microsoft Store shows yours. A Home licence is enough for the VM: https://www.microsoft.com/d/windows-11-home/dg7gmgf0krt0. For the upgrade of this PC, open Settings > System > Activation, then **Upgrade your edition of Windows**; the Store shows its price before you buy. In our lab, seven earners in the VM made about $0 to $1.50 a month on a hosting-class line. A home line can earn more, but we have not measured it.

## Install

1. Download the Windows 11 ISO from Microsoft: https://www.microsoft.com/software-download/windows11
2. In **Security**, choose **Choose the Windows 11 ISO** and pick the file.
3. Pick the edition of your key (Home or Pro) and type the key. CashPilotClub opens the ISO and checks that it has that edition before anything changes.
4. Choose **Install**. Windows shows one permission prompt, for Windows PowerShell, with Microsoft as the publisher.
5. Wait. Windows installs itself in the VM, in about 30 to 60 minutes. The page shows the current step. When the build ends, CashPilotClub proves the fence and shows each step of the proof.

What the permission prompt does:

- It builds the VM, its own Hyper-V switch and NAT, the port rules on its network adapter, the host firewall rules and a guard task that runs as SYSTEM.
- It adds your Windows account to Hyper-V Administrators. That group can control every VM on this PC, so other programs that run as you can too. The guard checks the VM every 60 seconds and cuts it off if its fence changes.
- It approves the network the PC is on now as the one the VM earns on. The VM never earns on a metered connection.

CashPilotClub keeps the passwords of the two guest accounts (`cpadmin` and `earner`) in Windows Credential Manager. The key goes to setup once and is not kept.

## Install your earners

On Windows you install earners by hand in the VM:

1. Choose **Show its screen**. The VM window opens.
2. Download each earner from its official download page inside the VM, install it and sign in.
3. Never sign in to your email, wallet or password manager inside the VM. Never type a password of this PC, or your CashPilotClub one, in the VM window: an app in the VM can draw a fake password box there.

If the VM locks, use the guest's `earner` account to sign back in. On the host, search Start for **Credential Manager**, then open **Windows Credentials > Generic Credentials**. CashPilotClub stores the guest passwords in `CashPilot Desktop:securevm-guest-passwords`. Credential Manager hides the value, so open PowerShell under the Windows account that installed the VM and run this command to show the guest's `earner` password.

```powershell
& "$env:LOCALAPPDATA\Programs\CashPilot Desktop\CashPilot Desktop.exe" --vm-earner-password | Write-Output
```

For a portable copy or a custom install location, use the full path to that CashPilotClub executable. Type the password on the VM's Windows sign-in screen.

The Security page does not yet move earners into the VM or read their state from inside it. Check them in the VM window and on each vendor's dashboard.

## Verify and stay safe

- **Verify the fence** runs setup again on the VM there is and proves the fence afresh. It keeps the VM, its disk and the earners in it.
- The guard starts the VM when Windows starts, and only when the live fence is the proven one. When anything changes, the guard cuts the VM off the network and the page says why.
- The page shows when the fence was last proven and how many packets it blocked.

## Remove

Choose **Remove the Secure VM**. Windows shows one permission prompt. CashPilotClub removes the VM, its disk, the switch, the NAT, the firewall rules and the guard task. Anything it could not remove is listed with the reason.

Two things stay on purpose, and you can remove them by hand:

- Your account in Hyper-V Administrators. In elevated PowerShell: `Remove-LocalGroupMember -SID S-1-5-32-578 -Member <your SID>`.
- The vTPM guardian's two certificates, in `certlm.msc` under Shielded VM Local Certificates. A copy or backup of the VM needs them to start, so delete them only if you keep no copy.

Enhanced Session stays off until you turn it on again in Hyper-V Settings.

Uninstalling CashPilotClub Desktop does not remove the Secure VM. Remove it in CashPilotClub first.

## The Windows download is not code-signed

CashPilotClub Desktop for Windows is not code-signed yet.

- **SmartScreen** may warn when you open the download. Choose **More info**, then **Run anyway**.
- **Smart App Control** (Windows 11) may block CashPilotClub or its Secure VM guard. Microsoft Defender's cloud check can allow an app it considers safe. If it cannot make that determination, Smart App Control requires a valid signature. It has no exception for one app. Check the setting in Windows Security > App & browser control > Smart App Control. If it blocks CashPilotClub, you have two choices:
    - Turn Smart App Control off on that page. Microsoft names this as the way to run an app it blocks. Turning it off lowers this PC's protection against all untrusted apps, not only this one. Recent Windows updates let you turn it on again later without reinstalling Windows, where the page offers it. With optional diagnostic data off, turning it on again needs a reset or a reinstall of Windows.
    - Keep it on, and run CashPilotClub on another computer until the Windows build is code-signed.

    Microsoft's [Smart App Control FAQ](https://support.microsoft.com/en-us/windows/security/threat-malware-protection/smart-app-control-frequently-asked-questions) explains turning it off and on again.

The admin prompt is not affected: it elevates Windows PowerShell, which Microsoft signs.

### Check the download

The current release has a `SHA256SUMS` file with one line per download. Print the SHA-256 of your file and compare it with that file's line. The commands below use the installer, `CashPilot-Desktop-windows-amd64-setup.exe`. For the portable app, put `CashPilot-Desktop-windows-amd64.exe` in its place.

On Windows, in PowerShell:

```powershell
Get-FileHash .\CashPilot-Desktop-windows-amd64-setup.exe
```

On macOS:

```bash
shasum -a 256 CashPilot-Desktop-windows-amd64-setup.exe
```

On Linux, with `SHA256SUMS` in the same folder, this checks matching release filenames and prints `OK` for each. Because `--ignore-missing` silently skips renamed files, confirm that the output explicitly prints your downloaded filename followed by `OK` (or check a specific file directly with `grep 'CashPilot-Desktop-windows-amd64-setup.exe' SHA256SUMS | sha256sum -c -`):

```bash
sha256sum -c SHA256SUMS --ignore-missing
```

With the GitHub CLI, you can also check that the file has a build attestation from the CashPilot-Desktop repository. The command needs the GitHub CLI signed in to any GitHub account first: run `gh auth login`. For the installer:

```bash
gh attestation verify CashPilot-Desktop-windows-amd64-setup.exe -R GeiserX/CashPilot-Desktop
```

For the portable app:

```bash
gh attestation verify CashPilot-Desktop-windows-amd64.exe -R GeiserX/CashPilot-Desktop
```
