# Secure VM for CashPilot Desktop on Linux

Status: proposed. Bead `CashPilot-Desktop-xco`. Two reviews of the first draft (security, and feasibility against the code) are folded in.

Paths under `scripts/` and `app/`, and the files `docs/secure-vm.md` and `docker-compose.worker.yml`, are in [GeiserX/CashPilot](https://github.com/GeiserX/CashPilot). Every other path is in this repository.

## The problem

On macOS, Desktop can put earners in one shared, fenced VM per computer (`internal/macvm`, [secure-macos-vm.md](secure-macos-vm.md)). The user installs it with one click, checks it with one click and takes it away with one click. Each earner is placed either on this computer or in the VM. The Windows engine (`internal/winvm`, [secure-windows-vm.md](secure-windows-vm.md)) exists but is not wired yet. On Linux, the Security page says "The Secure VM is not available on this system yet", because `newSecureVMEngine` returns no engine on every system but macOS (`securevm_other.go:1-21`).

Linux is where a VM matters most for Docker earners. On macOS and Windows, Docker already runs its containers inside a VM. On Linux, the containers share the user's own kernel ([managed-runtime.md](managed-runtime.md)). One kernel bug in a closed-source earner's container is one step from the user's files and logins.

The CashPilot server already ships a Linux Secure VM: `scripts/cashpilot-vm` in GeiserX/CashPilot (PRs #910 and #958). It was tested on Ubuntu 24.04, Debian 13, Fedora 45, Rocky 10 with SELinux enforcing, and Arch. Install, the red then green proof, a reboot and remove all passed.

## What we decided

**The Linux Secure VM is the server's Secure VM, run on the Desktop computer and tied to this Desktop only.** Desktop does not build a second Linux VM.

- The guest is the server's: Debian 13 under QEMU/KVM, a CashPilot worker inside it, and each earner a container in that worker, under gVisor by default.
- The fence is the server's: the guest's network sits in its own network namespace, and the guest reaches the internet and one hole only. A guard checks the whole namespace every 60 s and cuts the guest on any change.
- There is one fence implementation for both products. The script gains a **Desktop mode** for what is different here (below). Desktop runs a pinned copy of it.
- The guest's worker belongs to this Desktop only. It gets its own key, its own listener and its own command path. It does not turn Desktop into a hub for other workers, and it works on a Desktop that is joined to a CashPilot server.
- Placing an earner in the VM uses the worker deploy that Desktop already has. A wrapper makes sure that it never stops to ask a question and never leaves an earner running twice.
- Whether an earner runs in the guest comes from the worker's heartbeat, which Desktop already stores with the worker's containers and their state (`internal/store/fleet_commands.go:28-36`).

### Why not something else

- **Linux desktop builds of the earners in a guest with a screen.** Most desktop-only earners have no Linux build. Those that do would need a display stack in the guest, a reader for "running" and "signed in", and a VNC path. The Docker earners, which are what a Linux user runs, would gain nothing. A screen can come later as a second kind of guest if a real earner needs it.
- **A Windows guest under KVM.** It would run every Windows earner. But it needs the user's Windows ISO and licence key, about 6 GB of RAM and a new fence for QEMU. That is the Windows Secure VM's job, on a Windows host.
- **A Go rewrite of the script.** On Linux the script is proven on five distros, has its own tests and its own lab traps written down. A rewrite would fork it, and a fix would land in one product only.

## How it works

### Desktop mode in the script

These changes go to GeiserX/CashPilot first, in one pull request with tests. Desktop then pins that commit. The server's own mode does not change.

1. **The UI is the namespace's host end.** `--desktop` sets the UI address to the host end of the veth pair (`VH_IP`, `scripts/cashpilot-vm:172`) and counts it as local (`UI_LOCAL=1`). Today `UI_LOCAL` is decided before the veth exists (`scripts/cashpilot-vm:1418-1421`), so the host's `CPVM-IN` chain would drop every heartbeat (`scripts/cashpilot-vm:484-490`). The guest's worker URL becomes `http://VH_IP:<port>` too, so it does not follow the laptop's LAN address of the moment (`scripts/cashpilot-vm:1425-1430`).
2. **Both directions are scoped to the veth.** The host accepts the guest's connection only on `-i cpvm-host`, from the guest's address, to `VH_IP` and the one port. The DNAT that lets the UI reach the guest's worker matches `-d VH_IP` only, not every local address as today (`scripts/cashpilot-vm:474-490`). A rules test renders both lines.
3. **The positive probe is authenticated.** Today the self-test only checks that a TCP connection to the UI port opens (`scripts/cashpilot-vm:1641`). It also leaves exactly that tuple out of the forbidden probes (`scripts/cashpilot-vm:1567`). In Desktop mode, the probe asks `/api/health` and checks Desktop's answer. A probe to another port on `VH_IP` must time out.
4. **A status file the user can read.** The script runs under `umask 077` (`scripts/cashpilot-vm:31`), so `fence.json` and the config are root-only. Desktop mode adds `/run/cashpilot-vm/status.json`, mode 0644, written atomically on every guard pass. It holds `install_id`, `ui_url`, `boot_id`, `guest` (running or stopped), `guard` (state, reason, checked_at) and `proof` (idle or running). Stop, remove and the start of a proof rewrite it first.
5. **A worker key issued by Desktop.** The shared fleet key never enters the guest. Desktop issues a key for this one worker before the install (`SetFleetDeviceIssuedKey`, `internal/store/fleet_commands.go:42`). The script takes it on standard input, the guest's worker uses it, and Undo revokes it. Today the script puts the shared key into cloud-init, the seed image and the guest's `.env` (`scripts/cashpilot-vm:1238-1248`). A scoped key there can only speak for this one worker.
6. **Pins.** `--ref` is the pinned commit, never `main`. Today the default ref is `main`, and the guest's compose file is checked against a fixed hash (`scripts/cashpilot-vm:53-56, 1312, 1378`). The worker image is pinned by digest, not by a tag (`docker-compose.worker.yml:126`).
7. **`remove --json`.** It prints `{removed, kept, left}`. `kept` names the host-wide changes the install made and remove does not undo: IPv4 forwarding and the packages it installed (`scripts/cashpilot-vm:503, 1018`).
8. **A polkit policy for fixed actions.** The install adds a policy that lets the owner run `/usr/local/sbin/cashpilot-vm` with `status`, `verify`, `start`, `stop` and `remove` after an admin password prompt. `pkexec` then runs only a root-owned file.

### Root

Desktop never asks for root on Linux today. It prints a command for the user to run instead (`internal/runtime/engine_state.go:169`). The Secure VM needs root for install, remove, start and stop.

- **The first install** runs one command as root: download the pinned script into a root-only folder, check its SHA-256 there, then run it. The check and the run happen as root on the same file, so nothing can swap it in between. The server's printed command checks a file the user can write and then reopens it under `sudo` (`docs/secure-vm.md:46`). Desktop mode closes that gap.
  - Desktop can be root-owned, so that the user cannot write it (a distro package, AUR's `/usr/bin`). Then Desktop runs that command through `pkexec`, and polkit asks for the password in the desktop's own dialog.
  - When Desktop runs from a folder the user can write (the tarball), Desktop does not use `pkexec` on itself. A root prompt for a file the user can change would hand root to whatever changed it. The page shows the command, and the user runs it with `sudo`.
- **After the install,** every action runs the root-owned `/usr/local/sbin/cashpilot-vm` through `pkexec` and the polkit policy above.
- **The worker key** goes in on standard input through an anonymous pipe. It never appears in argv, in a file Desktop writes or in the journal.

Status and the green self-test need no root. Status reads `status.json` and the heartbeat.

### The VM's own listener

- Desktop opens a listener for the VM only, on `VH_IP` and a fixed port chosen at install and saved. It does not follow `FleetPort` or `FleetBindAddress`, so a change there does not cut the guest off (`app.go:1445-1451`).
- It binds with `IP_FREEBIND`, because `VH_IP` exists only once the script's network unit has run. It closes on shutdown and in daemon mode.
- It serves `/api/health`, `/api/workers/heartbeat` and `/api/workers/retire`, and nothing else: no `/metrics` (`fleet_server.go:195-203`).
- It accepts only the VM's own worker key, only from the guest's address, only on `VH_IP`. Other local users and containers can open a connection to `VH_IP`, so the key and the address checks are what keep them out.
- It works whatever the hub switch says. Today a heartbeat gets 403 unless `FleetServerEnabled` is on (`fleet_server.go:240-248`), and commands are refused on a Desktop joined to a server (`lead_workers.go:92-100`). The VM's worker gets its own path past both.
- The heartbeat decoder keeps `system_info.secure_vm` (`fleet_server.go:65-87`), and `containers_listed`. When the guest's Docker cannot list its containers, Installed and Running read unknown, never no.

### Status on the page

`securevm.Status.Platform` becomes `"linux"`. The page shows the fence as held only when all of these hold:

- `status.json` is fresh (`checked_at` within 600 s, the server's `VM_FENCE_STALE`, `app/layers_ui.py:232`), from this boot (`boot_id`), for this Desktop (`install_id` saved at install, `ui_url` is this Desktop's VM listener).
- the guard says `ok`, the guest runs, and no proof is running.
- the worker's last heartbeat carries `secure_vm.fence` `ok`, and it is fresh too.

| Reading | Page |
|---|---|
| no `status.json`, no units | Installed false |
| all of the above | Network connected, Fence held |
| guard `failed` | Network disconnected, Fence cut, with the guard's reason |
| stale, from another boot, another install, or unreadable | Fence unknown, never held |
| guest stopped | Network off |
| `status.json` for another UI | "A Secure VM for another CashPilot is installed here" |

The page has no platform checks (`frontend/src/render/securevm.ts`), but some of its words name macOS: the administrator prompt, Apple's licence, pf, softnet, Bonjour and Tart. Each gets a Linux form, chosen by `Platform`, in every locale. "Open the VM's screen" is hidden on Linux: the guest has no screen.

### Verify

Verify asks the guest's worker for a self-test (the worker route exists, `app/worker_api.py:2968-2990`, and Desktop's client gains the call). The host's guard runs the probes within a minute, and the answer comes back in the heartbeat. The page waits for an answer newer than the request.

The red proof, which opens the fence on purpose, does not run on the user's computer. The script itself says to run it only on a throwaway host (`scripts/cashpilot-vm:1727`). It runs in CI on every pull request that touches this code (below). This is a real difference from macOS, where the red proof runs at install, and the page says so.

### Placing an earner

Placement is one non-interactive step with a saved state, so a restart in the middle resumes it.

- **Into the VM.** Desktop checks every approval first (shared identity, worker identity, replace), sets them itself, and refuses rather than asks when something is unclear. Then it stops every copy of the earner here and checks they stopped. Then it deploys to the VM's worker. An answer that may have been lost (`workerapi.Error{Unknown: true}`, `internal/workerapi/client.go:300-326`) becomes `securevm.MayStillRun`, and the copies here stay stopped.
- **Back here.** Desktop removes the earner from the worker and reads the reply in full (a `proxied_error` inside a 200 counts as a failure). Only then does it start the earner here.
- **While a move runs,** Start and Deploy for that earner wait. The page shows pending, uncertain and failed moves.
- **A move starts the earner fresh.** The deploy sends the earner's settings, not its data (`internal/workerapi/client_spec.go:107-176`). So earners that keep an identity or a store stay locked until a migration exists.

**Which earners may go in.** Docker earners, listed on the Security page (today it lists only desktop-only apps, `app_securevm.go:44-58`). Locked, each with its reason:

- terms that forbid containers or VMs (`requirements.container_prohibited`, `guest.refused: terms`).
- an identity or store that would be lost (`workerapi.KeepsIdentity`), which includes Mysterium.
- a GPU or a serial device: the guest has neither (kryptex, srbminer, onocoy).
- seed-file wallets and custom services, which remote deploys refuse (`internal/workerapi/client_spec.go:55-63`).

Desktop-only earners stay locked on Linux, with the reason "This app has no Linux version for the Secure VM."

### Undo

Undo first brings each earner back here, or leaves it stopped if the user says so. Then it runs `remove --json` through `pkexec`. Before the guest stops, its worker asks to be forgotten (`/api/workers/retire`), and Desktop's VM listener answers it: the fleet row and the issued key go. Desktop shows `{removed, kept, left}` as on macOS, then checks again as the user.

## Limits

- **x86_64 with `/dev/kvm` only.** The script refuses aarch64 (`scripts/cashpilot-vm:1082`), and gVisor is pinned for x86_64. An Arm Linux PC gets "not available", with the reason.
- **systemd distros only** (`scripts/cashpilot-vm:1087-1089`).
- **One Secure VM per computer.** If the server's `cashpilot-vm` is installed here for another UI, Desktop says so and installs nothing. The names and the subnet would collide.
- **No desktop-only earners,** and no earners that keep an identity, until a migration exists.

## How we test it

- **Unit tests, on every PR.** The status table above, including a stale reading, another boot and another install never reading held. The listener refusing another key, another source and `/metrics`. Placement with a lost reply keeping the host copy stopped. The key never in argv. The pin check failing on a changed script. Each test fails without its fix.
- **The real VM in CI.** GitHub's hosted `ubuntu-latest` runners give `/dev/kvm`, and the repo is public, so they cost nothing. One job builds Desktop and drives the engine headless: install, the self-test, the red proof, a guard cut after a changed rule, and remove. A changed fence must turn the job red.
- **Not on Apple silicon.** The Studio and the Mac minis cannot run this guest. Apple silicon has no x86 hardware virtualization, so an amd64 guest under KVM is impossible there.

## The order of the work

1. The server: Desktop mode, with rules tests. One PR in GeiserX/CashPilot.
2. This note.
3. Desktop: the VM listener, its key and path, and the heartbeat fields. Unit tests.
4. Desktop: `internal/linuxvm` (pin, root steps, engine, status), `securevm_linux.go`, the Linux strings.
5. Desktop: placement and the earner list.
6. Desktop: the CI job with `/dev/kvm`.

Each step is one pull request, and nothing is released until the owner says so.

## Open questions

- Should Desktop offer this VM when the host has no Docker? The guest has its own, so it could be the only runtime. We plan to allow it.
- The guest takes 2 GB of RAM, 2 CPUs and a 20 GB disk by default (`scripts/cashpilot-vm:1378`). Should the page let the user change them at install?
