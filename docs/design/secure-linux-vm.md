# Secure VM for CashPilot Desktop on Linux

Status: proposed. Bead `CashPilot-Desktop-xco`.

Paths under `scripts/` and `app/`, and the files `docs/secure-vm.md`, `docker-compose.worker.yml` and `tests/test_cashpilot_vm.py`, are in GeiserX/CashPilot at `2ac5cf98`. Every other path is in this repository at `5b2a5d8`.

## The problem

On macOS, Desktop can put earners in one shared, fenced VM per computer (`internal/macvm`, [secure-macos-vm.md](secure-macos-vm.md)). The user installs it, checks it and takes it away with one click each. Each earner runs either on this computer or in the VM. The Windows engine (`internal/winvm`, [secure-windows-vm.md](secure-windows-vm.md)) exists but is not wired yet. On Linux, the Security page says "The Secure VM is not available on this system yet". The reason is that `newSecureVMEngine` returns no engine on any system but macOS (`securevm_other.go:1-21`).

Linux is where a VM matters most for Docker earners. On macOS and Windows, Docker already runs its containers inside a VM. On Linux, the containers share the user's own kernel ([managed-runtime.md](managed-runtime.md)). One kernel bug in a closed-source earner is one step away from the user's files, logins and LAN.

The CashPilot server already ships a Linux Secure VM: `scripts/cashpilot-vm` (PRs #910 and #958). It was tested on Ubuntu 24.04, Debian 13, Fedora 45, Rocky 10 with SELinux enforcing, and Arch. Install, the red then green proof, a reboot and remove all passed on each of them.

## What we decided

**The Linux Secure VM is the server's Secure VM, run in a new Desktop mode. In that mode the guest never opens a connection to this computer. Desktop calls into the guest. Nothing in the guest calls out to Desktop.**

- **The guest is the server's.** Debian 13 runs under QEMU/KVM with a CashPilot worker inside it. Each earner is a container in that worker, under gVisor.
- **The fence is the server's, made stricter.** The guest's network lives in its own network namespace. A guard checks the whole namespace every 60 s and cuts the guest on any change. In Desktop mode the guest can reach the internet and nothing else. Its traffic leaves only through the interface of the verified default path. It has no hole toward the host or the LAN.
- **Desktop calls the guest's worker directly.** It uses the existing `internal/workerapi` client at the namespace's veth address (`VN_IP`, by default `10.213.0.6:8081`). It authenticates with a key that root makes at install. So Desktop needs no VM listener, no TLS pin, no fleet row, no issued key, no hub-switch bypass and no heartbeat decoder change. The worker code does not change.
- **Root is asked for twice.** The first install is one command the user copies and runs with `sudo`. After that, Start, Stop and Undo go through a root-owned wrapper that takes exactly one word, run with `pkexec` under the default admin prompt. Verify and Status need no root.
- **The page says "held" only when that is proven.** Status comes from a file that the root guard writes on every pass. The file must be fresh, from this boot and from this install. The guard must have seen an exact match, and no network change may be pending. The last green self-test must also carry the generation in force now.
- **While the VM is installed, Desktop never creates or starts the eight allowlisted earners on this computer.** Its Docker client refuses them as long as root's `install.json` names this user. Nothing in SQLite takes part in that check. Placement is VM-first and create-only: an allowlisted earner is deployed into the VM from its saved settings. Nothing is moved, and nothing in the guest is ever replaced.
- **Undo deletes the VM's earners and keeps their settings.** It reports `{removed, kept, left}` from a ledger the install wrote.

There is one fence implementation for both products. The Desktop-mode changes land in GeiserX/CashPilot with tests, and Desktop embeds a pinned copy of the script. Version 1 gives the user less than macOS on purpose. Each cut and its reason is under Limits.

### Why not something else

- **The guest heartbeats to a Desktop listener on the veth.** It needs a hole from the guest into a host process, a bypass of the hub switch and a fleet row with an issued key. It also needs a TLS pin, so that a local process cannot squat the port while Desktop is closed. It also needs a new worker release and new heartbeat fields. Reversing the direction removes all of them.
- **A root request socket.** A socket-activated root service would take one-line requests from Desktop and reach the guest over the script's `guest_ssh`. It would have no network path at all and live status. But it adds a root bash request parser that any process of the owner uid can reach with no password, and that includes remove. A one-word wrapper behind the admin prompt is a smaller root surface.
- **virtio-vsock or a 9p share between host and guest.** AF_VSOCK skips the namespace's netfilter in both directions, so it would need a second fence. A 9p or virtiofs share gives the guest kernel a file server on the host. The macOS design turned shared folders off for the same reason ([secure-macos-vm.md](secure-macos-vm.md)).
- **Moving earners that already run here into the VM and back.** A move keeps a host copy that a background loop or a joined server can restart. It also loses any identity the earner kept. Version 1 places new copies only.
- **A per-earner placement record that every host path checks.** Host containers start from more than a dozen places, among them proxy recovery and auto-restart. A record in one SQLite file also misses a second data dir and a crashed helper. One check on Desktop's Docker client, keyed on a root-written file, covers all of them.
- **A custom polkit policy.** A policy file can be widened by mistake and can be left behind after remove. The default `org.freedesktop.policykit.exec` action asks for the admin password every time, which is enough for three verbs.
- **Linux desktop builds of earners in a guest with a screen.** Most desktop-only earners have no Linux build. Those that have one would need a display stack, a "signed in" reader and a VNC path. The Docker earners that Linux users run would gain nothing from it.
- **A Windows guest under KVM.** It needs the user's Windows ISO and licence key, about 6 GB of RAM and a new fence. That is the Windows Secure VM's job, on a Windows host.
- **A Go rewrite of the script.** The script is proven on five distros and has its own tests and recorded lab traps. A rewrite would fork it, and each fix would then land in one product only.

## How it works

### The network path

There is one path, and it runs from Desktop to the guest's worker. The guest has no path to any host or LAN address.

**Desktop to the worker.** The script's `net_up` already gives the host a connected route to the veth /30: `VH_IP` (`.5`) on `cpvm-host` and `VN_IP` (`.6`) in the namespace (`scripts/cashpilot-vm:169-178`, `:356-382`). Inside the namespace, `cpvm:worker-dnat` already sends `VN_IP:8081` to `GUEST_IP:8081` (`:278`). `cpvm:worker-in` lets it through (`:295`), and `cpvm:worker-snat` rewrites the source to the tap's address (`:283`). Desktop dials `http://VN_IP:8081` with `workerapi.Client` (`internal/workerapi/client.go:121-128`). It uses `GET /api/status`, `GET /api/containers`, `GET` and `POST /api/containers/{slug}/deploy-checked` and `DELETE /api/containers/{slug}` (`app/worker_api.py:3011`, `:3033`, `:3077`, `:3117`, `:3406`). The guest's compose keeps publishing 8081 on all of the guest's addresses (`CASHPILOT_WORKER_BIND_ADDR=0.0.0.0`, `scripts/cashpilot-vm:1245`). The DNAT needs that.

**What each worker route can prove.** `/api/status` returns `client_id` and `docker_available`, but no architecture (`app/worker_api.py:3011-3030`). Architecture is only in the heartbeat (`:893`), so Desktop takes `amd64` from the pinned guest image. `/api/containers` serves an inventory up to 600 s old (`app/orchestrator.py:6864-6880`), and an empty list when Docker cannot list (`:7016-7031`). So it is used only to show and adopt containers, never to decide that one is absent. Absence comes from `GET .../deploy-checked`, which looks the name up live.

**The worker runs without a UI.** The guest's worker gets an empty UI URL. Then it starts no heartbeat or activity loop (`app/worker_api.py:1515-1522`) and never enrols, so `_worker_key` stays unset. `_active_key()` returns `CASHPILOT_API_KEY` (`app/worker_api.py:360-362`), which `_verify_api_key` accepts (`:374-392`). `/api/health` is not degraded without a UI (`:4037`, `:4055`). The guest's LAN fence still works, because a worker with no UI treats its list of fleet exits as empty, not unknown (`app/lan_fence.py:661`).

There is one trap here. The base compose sets `CASHPILOT_UI_URL=${CASHPILOT_UI_URL:-http://server-a:8080}` (`docker-compose.worker.yml:148`). `:-` replaces an empty value as well as a missing one, so leaving the variable out of `.env`, or setting it empty there, gives the worker `http://server-a:8080`. `cleartext_allowed` accepts a dotless name (`app/cleartext.py:73`), so the worker would then send its bearer to whatever `server-a` resolves to. Desktop mode therefore sets `- CASHPILOT_UI_URL=` with an empty value in the guest's `docker-compose.override.yml`, which wins over the base file. A unit test checks the rendered line, and the KVM test reads the variable inside the running worker.

**The key.** Root generates a 256-bit key at install (`head -c 32 /dev/urandom`, base64url, which fits the charset the script already checks at `:1464`). Root writes it in two places. The first is the guest's `.env` through the cloud-init seed, which is deleted after first boot (`:1510`). The second is `/var/lib/cashpilot-vm-desktop/worker.key`, mode 0400, owned by the install's owner uid. It is not the fleet key. Desktop keeps no copy and reads the file on each call.

**Why a forwarded client cannot reach the worker.** A LAN peer or a host container is forwarded through the host. Three layers apply, and not each to every client:

1. In Desktop mode the host has no DNAT. The server mode's `CPVM-PRE` and `CPVM-OUT` chains use `--dst-type LOCAL` (`:477-478`), which let any LAN peer reach the worker port. They are not created. This closes the path for a peer that dials the host's own address. It does nothing for a peer with a route to `VN_IP`.
2. The host's `CPVM-FWD` drops its accept for the DNAT (`:482`) and ends with `-o cpvm-host -j DROP`. Only replies to the guest's own connections go toward the veth. This stops every forwarded client, a routed LAN peer and a host Docker container alike.
3. The namespace's `cpvm:worker-dnat` gains `-s VH_IP/32`, so only connections that start on the host are translated. A routed LAN peer keeps its LAN source, because `CPVM-POST` masquerades only toward the uplink. A packet aimed at `VN_IP` itself meets the namespace's `INPUT` policy DROP (`:286-290`).

A routed LAN peer meets layers 2 and 3, and each stops it alone (KVM steps 4a and 4b). A host Docker container meets layer 2 only. Docker's masquerade rewrites its source to `VH_IP`, so layer 3 matches it, and the bearer is the layer behind layer 2. Limits says when Docker puts its own rules ahead of layer 2.

**A host-origin client meets the bearer only.** Any process on this computer can open TCP to `VN_IP:8081`. That includes a host-network container and a rootless container network that opens host sockets. The 0400 key stops them all: without it every route that matters answers 401.

**Why a local process cannot get the bearer.** No unprivileged process can answer for `VN_IP` or move Desktop's connection. Only root sets addresses, routes, policy rules and packet filters. Desktop sends the bearer only to the `worker_url` in the root-written `install.json`, never to an address the guest reports. The client is built for this one target:

- `Transport.Proxy` is nil. The default client (`internal/workerapi/client.go:343-350`, a bare `&http.Client{}`) honours `HTTP_PROXY`, and `10.213.0.6` is not loopback, so without this the bearer would go to the user's environment proxy. The same leak exists today for fleet workers. That fix is a separate small PR.
- The dialer binds the socket to the device `cpvm-host` (`SO_BINDTODEVICE`, which an unprivileged process may set since Linux 5.7) and its source to `VH_IP`. It refuses any address but `VN_IP:8081`. A VPN's policy routing cannot send the request out another interface. When the veth is gone, the bind fails and nothing is sent.
- Status, `DeployState` and container-list calls have a 2 s deadline for the whole request, dial included. A checked deploy keeps the timeout that `DeployChecked` takes (`internal/workerapi/client.go:236`), from `DeployTimeout` (`:497`). The typed DELETE takes `CommandTimeout` for a removal (`:504`), because the worker stops the container first.

So no transport-layer authentication is needed. Redirecting a device-bound connection needs root, and root is trusted here.

**Processes of the owner's own uid are trusted.** They can read `worker.key` and drive the guest's worker, exactly as they can already read Desktop's database and settings and use the owner's Docker socket. The key keeps out other users, containers and the LAN, not the owner's own programs. The macOS and Windows engines draw the same line.

**Why the guest cannot reach the host or the LAN.** Desktop mode does not emit `cpvm:ui` (`:296`). Every `10.0.0.0/8` address, `VH_IP` included, then hits the `rfc1918-10` drop (`:60-72`). The other private, CGNAT, link-local and metadata ranges are dropped the same way, and so are every host address and the home's public IP (`:303-313`). The only accept from the tap is `cpvm:internet` (`:314`). The host's `CPVM-IN` has no UI accept (`:486-488`). It accepts replies on `cpvm-host` and drops everything else.

**IPv6 is off on every link of the path.** The script already turns it off inside the namespace (`:361`), on the host end of the veth (`:367`) and in the guest (`:1236-1237`). The namespace fingerprint covers the namespace's own sysctls (`all`, `default`, the tap and the namespace end of the veth) and its full `ip6tables-save` (`:337-344`, `:427`). Turning IPv6 back on inside the namespace is drift, and the guard cuts. The guard does not see the guest's sysctls. An escaped earner that turns IPv6 on in the guest still gets nowhere: the namespace has IPv6 off on the tap, so no IPv6 packet from the guest is accepted or forwarded. The host end of the veth is out of the guest's reach. Desktop mode keeps all of this unchanged. KVM step 2 checks `disable_ipv6=1` on the tap and the namespace, and that the guest has no global or link-local IPv6 address.

**Where the guest's traffic may go.** The guard finds the uplink with the kernel's own forwarding lookup: `ip route get 1.1.1.1 from VN_IP iif cpvm-host`. That lookup applies policy rules and more specific routes. The result's device and gateway are the path. Three rules follow from it:

1. The host forwards the guest's traffic only out the uplink: `CPVM-FWD` accepts `-i cpvm-host -o <uplink>` and drops every other packet from `cpvm-host`. A split VPN or a tailscale table that would carry guest traffic out another interface meets that drop.
2. The namespace drops every public prefix in any routing table whose next hop differs from the path. Today it drops only links in the `main` table (`:234-244`). A public-numbered office subnet behind a VPN table, or behind a second router on the LAN, is then dropped before it leaves the namespace.
3. `CPVM-FWD` drops `-i cpvm-host -m conntrack --ctstate DNAT` first. A host DNAT that rewrites a public destination to a LAN address runs after the namespace's checks, so the host drops any guest connection it rewrote. That drop holds in an iptables chain whatever a native nftables chain decides, because a drop in any base chain wins.

Kernel routing that the guard does not model can then only take the guest offline. It cannot widen the fence. Two limits remain, and the page names the uplink for both:

- With a full-tunnel VPN or a tailscale exit node, the lookup's device is the tunnel, so the guest's traffic goes through the VPN.
- The uplink can be the TUN device of a userspace proxy that ends TCP itself, such as clash or sing-box in TUN mode. That proxy opens a new connection for each guest connection. It can send that connection to a LAN or loopback address. The namespace drops and `-o <uplink>` never see that second hop. A WireGuard, OpenVPN or tailscale tunnel forwards packets and does not do this.

The home's public IP is measured on the guest's own path: the egress lookup runs inside the namespace (`nsx curl`), not on the host (`:258`). So it reports the address the guest's traffic actually leaves from.

**IPv4 forwarding on a laptop without Docker.** `host_rules_ensure` turns on `net.ipv4.ip_forward` (`:504-506`). On a host where it was off, the laptop could then route for LAN peers, for example into `tailscale0`. In Desktop mode, if forwarding is off and the filter `FORWARD` policy is ACCEPT, the install sets the policy to DROP first and then turns forwarding on. It writes both changes to the ledger. Our `CPVM-FWD` jump still passes the guest's traffic. Docker sets the same policy when it turns forwarding on.

**What an escaped earner gets.** An earner that escapes gVisor and owns the guest can command its own worker, which it owns already. The key opens nothing on the host. Desktop treats every reply as untrusted. It caps bodies at 1 MiB (`internal/workerapi/client.go:306`). Every entry it uses must carry a 64-hex `container_id` and the name `cashpilot-<slug>`. Any status code but the expected one is an error. Desktop never reads fence state from the guest. The worker's own `secure_vm` report (`app/worker_api.py:583-609`) is not used.

### Root

Desktop never asks for root on Linux today. It prints a command for the user instead (`internal/runtime/engine_state.go:169`). The Secure VM needs root for install, start, stop and remove.

**The first install** is one command the page shows with a Copy button. Linux ships as a tarball the user can write (`.github/workflows/desktop-release.yml:347`). An AUR package that installs the binary to `/usr/bin` is prepared but not submitted (`packaging/aur/cashpilot-desktop-bin/PKGBUILD`, `CHANGELOG.md:220`). Desktop never runs `pkexec` on its own binary. A root prompt for a file the user can change would hand root to whatever changed it. Version 1 uses the printed command for the tarball and the package alike.

Desktop embeds the pinned script, with its SHA-256 as a Go constant. It writes the script to `~/.cache/cashpilot/cashpilot-vm-<sha>` and shows:

```sh
sudo sh -c 'set -e && d=$(mktemp -d) && trap "rm -rf \"$d\"" EXIT && cp -- "$1" "$d/cashpilot-vm" && echo "$2  $d/cashpilot-vm" | sha256sum -c --quiet - && bash "$d/cashpilot-vm" install --desktop --owner "$3" --ref "$4" --yes' sh '<cache path>' '<sha256>' '<uid>' '<commit>'
```

Root copies the file into a root-only directory, then checks and runs that copy, so nothing can swap the file between the check and the run. That closes the gap in the server's own printed command, which checks a file the user can write and then reopens it (`docs/secure-vm.md:46`). Values go in as positional parameters and are never spliced into the string. The script installs itself from that copy (`scripts/cashpilot-vm:1500`).

No secret crosses the boundary, because root makes the key. `--desktop` requires `--yes` and never reads `/dev/tty`, so the prompts at `:1451-1464` are never reached. The script refuses uid 0, a uid that does not exist, and a `SUDO_UID` that differs from `--owner`. The page has already shown the plan: what the VM costs, the packages it installs, and the host changes it makes.

**Before the command is shown,** Desktop lists the host copies of the eight allowlisted earners, in every state. One predicate defines a host copy, and the gate, this list and Place all use it. A container is a host copy when any one of three things holds. Its `cashpilot.service` label names one of the eight. Its name is `cashpilot-<slug>`, or starts with `cashpilot-<slug>-` or `cashpilot-tunnel-<slug>-` (`runtime.go:1535`, `copies.go:42`, `proxied.go:295`, `:318`). Its image repository is one of the eight catalog images. The runtime label does not count. `IsDesktopContainer` (`internal/runtime/desktop_containers.go:25-27`) is not used, because a container from Desktop's exported compose file carries `cashpilot.service` and `unless-stopped` but no runtime label (`internal/compose/compose.go:330-337`). The list is an unfiltered `ContainerList` with `All` on every engine Desktop can open: the resolved endpoint, `/var/run/docker.sock` and each socket that `fallbackSocket` looks for (`internal/dockerhost/dockerhost.go:174-205`). If any host copy exists, the page offers "Remove them from this computer first. Their settings stay." for Desktop's own copies. It names any other copy, such as one from an exported compose file, and says how to remove it. The command appears only once that list is empty. A list that cannot be read keeps the command hidden, with the reason. A socket that Desktop has no permission to open is skipped and named on the page, because Desktop could never have started an earner there.

**After the install** the root wrapper `/usr/local/sbin/cashpilot-vm-desktop` exists. It is POSIX sh, root-owned, mode 0755. It accepts exactly one argument. With `start`, `stop` or `remove`, it execs `/usr/local/sbin/cashpilot-vm` with the fixed arguments `start`, `stop` or `remove --yes --json`. Any other argument count or word exits 2. It exits 3 unless the root-owned directory `/var/lib/cashpilot-vm-desktop` exists. Only Desktop mode makes that directory, and remove deletes it last, so the wrapper never touches a server-mode install. It sets its own `PATH` and takes no key and no path. It never passes `verify`, so `--prove-red` (`:1714`) cannot be reached through it.

Desktop runs `pkexec /usr/local/sbin/cashpilot-vm-desktop <verb>`. If `pkexec` exits 126, the user dismissed the prompt and the page says "cancelled". If it exits 127 or `pkexec` is missing, there is no agent or no authorization, and the page shows `sudo /usr/local/sbin/cashpilot-vm-desktop <verb>` with a Copy button instead. Desktop reads the result from `status.json` or `remove.json`, so it does not need the terminal's output. The wrapper does not check the caller's uid. Only an admin can pass the default action, and an admin can already run `sudo`.

**Updates.** A new pinned script means Undo, then Install, in version 1. That is cheap because the earners are stateless and their settings stay in Desktop.

### Desktop mode in the script

These changes go to GeiserX/CashPilot in one pull request with tests. A golden render test proves that server mode renders the same as today, apart from the fixes listed under "Server-mode issues found on the way".

1. **Options** (`cmd_install`, `:1377-1394`). The parser accepts `--desktop` and `--owner UID`. Desktop mode refuses `--ui`, `--port`, `--worker-url` and `--host-worker`, requires `--yes`, refuses Unraid, and requires `--ref` to be a 40-hex commit (the default is `main`, `:1378`). `write_conf` (`:1369-1375`) adds `DESKTOP=1` and `OWNER_UID`. It skips the UI steps: `parse_url`, `resolve_ui`, the UI /16 check, `UI_LOCAL`, `pick_host_port`, the worker URL and the `/api/health` probe (`:1404-1408`, `:1412`, `:1414-1434`). It keeps `check_resources`, `pkg_plan`, `netfilter_plan` and `check_net_free` (`:1409-1411`, `:1413`).
2. **First persisted state.** Right after preflight and before `pkg_install` (`:1467`), the script creates `/var/lib/cashpilot-vm-desktop` (root, 0755), installs itself to `$BIN`, writes the wrapper and writes `install.json` with `phase=installing`. Today `$BIN` and the config come only at `:1496-1500`. From this point Undo works. `remove` in Desktop mode needs no config: it reads `net_base` and the ledger from `install.json`, which stays until remove ends (item 22).
3. **The network prefix.** `check_net_free` (`:1156-1164`) refuses any overlap, so an office VPN that advertises `10.0.0.0/8` blocks the default `/29`. Desktop mode accepts a route that covers the whole /29 with a shorter prefix. Desktop's client is bound to the device, so that route cannot take its requests. The guest side is checked, not assumed. A covering route in a table that a policy rule picks before `main`, such as tailscale's table 52, can win over the connected /30. Then strict reverse-path filtering drops the guest's packets, and `ip route get ... from VN_IP iif cpvm-host` fails. Item 7's check stops the install, and later the guard cuts because it finds no uplink. If a route overlaps with an equal or longer prefix, it takes the first free base of `10.213.0`, `10.214.0` and `10.215.0`. If none is free, it refuses and names the route. `install.json` records `net_base` and `worker_url`. The guard cuts if such a route appears later.
4. **Key** (`:1457-1464`). Generate it as above and write `worker.key` under `umask 077`, then `chown OWNER_UID` and `chmod 0400`.
5. **Usable KVM.** After `pkg_install`, run `timeout 5 "$q" -machine none,accel=kvm -nodefaults -display none -S -monitor none -serial none`. Exit 124 means KVM works. Any other exit dies with QEMU's message. Preflight only tests that `/dev/kvm` is a character device (`:1083`).
6. **Seed** (`write_seed`, `:1186-1337`). The `.env` drops `CASHPILOT_UI_URL`, `CASHPILOT_WORKER_URL`, `CASHPILOT_SECURE_VM_OF` and `CASHPILOT_PROXY_BIND_MOUNTS` (`:1241-1248`) and carries the generated key. These go together, because the provisioner runs under `set -e` (`:1279`): the tmpfiles entry (`:1251-1253`), the provisioner's `systemd-tmpfiles --create` (`:1288`) and `mkdir -p /run/cashpilot-vm` (`:1314`), and both binds in the override (`:1263-1274`). The override's `- CASHPILOT_SECURE_VM_OF=${CASHPILOT_SECURE_VM_OF}` line (`:1259`) goes too, or compose warns and sets it empty. The guard never writes into the guest. The override sets `- CASHPILOT_UI_URL=` empty and pins `image:` for both `cashpilot-migrate` and `cashpilot-worker` to one `readonly WORKER_IMAGE="drumsergio/cashpilot-worker:<ver>@sha256:<digest>"`, with `pull_policy: missing`. Today both are a bare `:3.4` tag with `pull_policy: always` (`docker-compose.worker.yml:29-30`, `:127-128`). `docker-compose.worker.yml` itself does not change, so `COMPOSE_SHA256` (`:57`) and its test (`tests/test_cashpilot_vm.py:62`) stay valid.
7. **The guest's path works before first boot.** The guest resolves through `1.1.1.1` and `9.9.9.9` (`:1209-1210`). The script writes `/etc/netns/cashpilot-vm/resolv.conf` with the same two servers, so `ip netns exec` gives the namespace the guest's resolvers. With the fence written and the tap still down, it runs `nsx curl -fsS --max-time 10 https://deb.debian.org/`. That is DNS and HTTPS from the namespace, over the host side of the guest's forwarded path. It starts in the namespace, so it crosses the namespace's `OUTPUT` chain, not the `FORWARD` chain the guest's packets cross. A failure stops the install with "a firewall or VPN on this computer blocks the VM's internet", and the step that failed.
8. **Namespace rules** (`render_ns_rules`, `:271-316`). `cpvm:worker-dnat` gains `-s $VH_IP/32`. `cpvm:ui` is not emitted. The public drops come from every routing table, as described under "Where the guest's traffic may go".
9. **Host chains** (`:474-501`). `HOST_CHAINS` holds `CPVM-POST`, `CPVM-FWD` and `CPVM-IN` only. `CPVM-POST` masquerades `-o <uplink>`. `CPVM-FWD` is, in order: drop `-i cpvm-host --ctstate DNAT`, accept `-i cpvm-host -o <uplink>`, accept replies `-o cpvm-host`, drop `-i cpvm-host`, drop `-o cpvm-host`. `CPVM-IN` has no UI accept. When the uplink changes, `host_rules_ensure` rewrites the chains like any other difference (`:515-523`).
10. **Path inputs and the egress cache** (`egress_ip`, `:250-266`). The path inputs are the route-get result, `ip -4 rule show`, the routes of every table, and the host addresses. The egress lookup runs inside the namespace. Its cache stores the inputs beside the IP, and a cache with other inputs is ignored, whatever its age (today the key is age only, `:255`).
11. **The guard fails closed on host rules.** In Desktop mode, a failed `host_rules_ensure` (`:701-706`) runs `link_cut` before it writes failed. Those rules hold the `CPVM-FWD` drops.
12. **A cut is a proven cut.** A new `tap_state` returns up, down or unreadable. Today `link_cut` treats any failed read as down (`:393-394`). `net_up` records the namespace's inode, and the guard compares it with QEMU's `/proc/<pid>/ns/net`. On unreadable or a mismatch, `link_cut` runs `systemctl stop cashpilot-vm.service`. It reports cut only when `MainPID` is 0 and no `process=cashpilot-vm` remains. Otherwise the state is failed with "could not cut the guest".
13. **One generation counter.** `$RUN_DIR/gen` counts every change that voids a proof: a network change, a rewrite, a drift repair, a host-rule repair and the first managed earner in the guest. A short `$RUN_DIR/link.lock` serializes three acts: raising the tap, writing `status.json` and changing `gen`.
    - `cashpilot-vm-netwatch.service` (`Restart=always`) runs `ip -4 monitor route address rule link` and calls `net-changed` on each line.
    - `net-changed` compares the live path inputs with those of the last render. On a difference it takes `link.lock`, increments `gen`, runs `link_cut`, writes `status.json` with "network changed", releases the lock, and starts the guard with `systemctl start --no-block`.
    - `guard_pass` notes `gen` when it renders. It connects and writes ok only under `link.lock`, and only if `gen` still holds what it noted plus its own increments. Otherwise it renders again, up to 5 times, then fails cut. At its end it re-reads `gen` and starts over if it moved, because `systemctl start` on a running guard queues nothing.
    - Our own `net_up` only replaces the same addresses, and the path inputs leave out `NET_BASE` addresses as `host_addrs` does (`:225-228`), so the monitor cannot feed itself.
14. **Full readback.** `ns_filter_matches` compares only comments and rule counts (`:420-434`), and the guard then saves the live result as golden (`:663`). `iptables-save` prints options in its own order (`-d` before `-i`), so the rendered text never matches it line for line (`:277`, `:295`, `:299`, `:310`). The expected lines therefore come from iptables itself. On each render, the script restores the rendered rules into a scratch namespace, runs `iptables-save` there, strips counters, deletes the scratch namespace and stores the result. Each pass then compares every `-A` line of the live save, counters stripped, with the stored lines. A difference is drift. The live result is never saved as golden.
15. **Every cut is recorded.** The drift-repaired branch (`:680-693`) adds `{at, reason}` to `cuts` (the last 5) and sets `last_cut`. A cut and repair inside one pass is then visible on the page, not hidden behind `ok`.
16. **Public status.** A new `write_status` writes `/run/cashpilot-vm-status/status.json`. It creates the directory with an explicit mode 0755, writes a tmp file, sets it to 0644, then moves it into place. `umask 077` (`:31`) makes `/run/cashpilot-vm` untraversable, so the file cannot live there. It is called at the end of every guard pass on every path, including `guard_fail` (`:607-610`), and by `net-up`, `start`, `stop`, `net-changed` and the proof. `push_state_to_guest` (`:582-592`, called at `:708`) is not called in Desktop mode.
17. **The proof is its own command and unit.** `selftest_once` returns its lines in a shell variable (`:1651`), and it runs inside the guard pass today (`:1704`).
    - `cashpilot-vm proof` runs the probes and writes `$RUN_DIR/proof.json` atomically. `cashpilot-vm-proof.service` runs it as a oneshot with `TimeoutStartSec=120`. It holds its own lock, not the guard's, so drift checks never wait for probes.
    - The guard starts it with `--no-block` after a pass whose tap is up and whose root call to the worker answers 200 with `docker_available: true`. It starts one in three cases. The last proof carries another `gen`. The last proof failed or timed out more than 5 minutes ago. The last proof is older than 6 h. So a proof never runs before QEMU, and a failed proof is retried within minutes, not hours.
    - The proof records the `gen` it started with. If `gen` moved by the end, it discards its result.
    - With no allowed hole, `probe_targets` excludes nothing (`:1566-1568`).
    - `run_controls` starts a canary with `systemd-socket-activate -l <addr>:<free port> --accept /bin/true` on each host address and on `VH_IP`. It ships with systemd, which preflight already requires (`:1087-1089`), and `pkg_plan` checks that it exists. The `host` and `host-veth` targets use the canary port, so their control is live on the exact tuple. A `skip` on them is a FAIL.
    - The UI probe (`:1641`) is replaced by a root `curl -q --noproxy '*' --interface cpvm-host` with the key to `http://VN_IP:8081/api/status`. It must answer 200 with a `client_id`.
    - `guest_layers` reads the guest's Docker directly with `guest_ssh` (`sudo docker ps -aq --filter label=cashpilot.managed=true`), not the worker's inventory. It reports FAIL when at least one managed container exists and `table ip cashpilot` is missing. Today that is a note (`:1666`). A count it cannot read is a FAIL. The guard reads the same count once per pass, with a 15 s timeout. It increments `gen` when the count first goes from 0 to more. It also increments `gen` when a read fails or times out while the last known count was 0. It then treats the count as unknown, not 0, until a read works. So a proof made with no earners never stays current through an unread count. The next proof reads the count itself and fails if it cannot.
    - The whole run is capped at 90 s. A run that hits the cap is not proven.
18. **Red proof, CI only** (`cmd_verify --prove-red`, `:1709-1785`). It passes only when at least one target has a live control and every target with a live control answers the guest, either reached or refused. Today one answer is enough (`:1743`). The red run also inserts `-I INPUT 1 -i $TAP -j ACCEPT` in the namespace, so `namespace-gateway` (`TAP_GW:22`, `:1578`) is reachable through the path it guards. In Desktop mode it also inserts `-I CPVM-FWD 1 -i cpvm-host -j ACCEPT`, which opens the DNAT drop and the non-uplink drop of item 9. Without it, a target routed off the uplink stays blocked for the guest, and the all-live rule fails. An example is `tailnet-dns` through `tailscale0` (`:1587-1589`), which is live through the host control (`:1610`). Today the red run opens only the namespace `FORWARD` and host `CPVM-IN` (`:1736-1739`). The guard's repair resets the whole namespace ruleset, and `host_rules_ensure` rewrites `CPVM-FWD` on any difference (`:515-523`), so the inserted rules go too.
19. **Install gate** (`:1516`). Replace the wait for `/data/.worker_key` with `wait_for 300` on the authenticated root `curl` to `http://$VN_IP:8081/api/status`. Then run one guard pass and one proof, and write `phase=ready`. The closing `cmd_verify` (`:1523`) is skipped.
20. **`install.json` and the ledger.**
    - The file is `/var/lib/cashpilot-vm-desktop/install.json`, mode 0644. Each step updates `step`, and the end writes `phase=ready`.
    - The ledger records what the install actually changed. `PKGS` is a bundle picked when any one tool is missing (`:1003-1015`), so on Arch it can name a `curl` that was already there. The script therefore asks the package manager for each package before and after `pkg_install` and records only those that were absent. It does the same for `kernel-modules-extra` (`:1058-1074`).
    - It also records whether `ip_forward` was already 1, whether it set the `FORWARD` policy, whether `cpvm-host` joined firewalld's trusted zone (`:531-537`), and whether `ensure_user` created the user (`:1339-1347`).
21. **Start and Stop.** `stop` writes `$STATE/stopped`, runs `systemctl disable --now cashpilot-vm.service`, runs `link_cut` and writes status. `start` removes the marker, runs `systemctl enable --now cashpilot-vm.service` and runs a guard pass. While the marker exists, the guard and `net-changed` keep the tap down and report `guest: stopped`. The guard timer and netwatch stay enabled, so status stays fresh. Today the guard raises the tap of a stopped guest on its next match (`:674-677`), and the enabled unit starts the guest at boot (`:900`).
22. **`remove --json`** (`:1844-1923`).
    - Desktop mode writes `phase=removing` first and skips the `worker_retire` block (`:1867-1886`), which needs a UI (`app/worker_retire.py:19-23`).
    - It undoes only what the ledger owns. Today it deletes the service user and the firewalld membership unconditionally (`:1913`, `:550-556`). It also removes `/etc/netns/cashpilot-vm`.
    - Forwarding and the `FORWARD` policy appear in `kept` only if the install changed them, each with the command to undo it by hand. Remove does not undo them, because Docker or a VPN set up later may rely on forwarding. Leaving the policy at DROP is the safe state.
    - Once the disk is gone and no guest process is left, it rewrites `install.json` with `phase=removed`. The file keeps `install_id`, `net_base` and the ledger, so a later run can still read them. The gate opens at `phase=removed`.
    - In Desktop mode `leftovers` (`:1814-1842`) skips what the ledger keeps: a user (`:1834`) or a firewalld trusted entry (`:1840`) that existed before the install. It also lists the netwatch and proof units, which the four-unit loop (`:1823`) misses. It does not list the cleanup entry point itself: the wrapper, `$BIN` (`:1828`) and `/var/lib/cashpilot-vm-desktop`.
    - When `leftovers` finds nothing, it deletes the wrapper, `$BIN` and `/var/lib/cashpilot-vm-desktop`, with `install.json` in it, last. Otherwise all three stay, so the next Undo can run. Today `$BIN` goes as soon as the disk does (`:1912`), and a later run cannot get past the wrapper.
    - A half-finished install with no config is removed from `install.json` alone. With no `install.json` at all, nothing but the directory, `$BIN` and the wrapper was written (item 2), so remove deletes only those.
    - It prints `{removed, kept, left}` to stdout and to `/run/cashpilot-vm-status/remove.json`, which is kept on purpose and is gone after a reboot.

### Server-mode issues found on the way

Five of the gaps above exist in server mode today. The script PR fixes 1 to 4 in both modes. Item 5 is filed as a separate CashPilot issue, because `stop` semantics are a server product decision.

1. **Guest traffic follows any host route.** `CPVM-FWD` accepts `-i cpvm-host` with no output interface (`:480`), and the public drops cover `main`-table links only (`:236`). A split VPN, a tailscale table or a host DNAT can carry guest traffic past the fence. The egress lookup runs on the host (`:258`), not on the guest's path. Items 8 to 10 fix this.
2. **A failed read counts as a cut.** `link_cut` ignores a failed `ip link set down` and treats a failed `tap_up` as down (`:393-394`). If the namespace handle is deleted while QEMU holds the namespace, the guard reports cut and the guest stays connected. Item 12 fixes this.
3. **The golden is blessed on a weak readback.** Comments and counts only (`:420-434`), then saved as golden (`:663`). Item 14 fixes this.
4. **The red run never opens the path to `namespace-gateway`.** `:1736-1739` opens `FORWARD` and `CPVM-IN`, and the any-one rule (`:1743`) hides it. A UI-asked self-test also runs inside the guard pass under its lock (`:1935`, `:1704`), so drift checks wait for its probes. Items 17 and 18 fix this.
5. **`stop` does not last, and remove deletes what it may not own.** The guard raises the tap of a stopped guest (`:674-677`), and the guest returns at boot (`:900`, `:1947`). Remove deletes a service user and a trusted-zone entry that may have existed before the install (`:1913`, `:550-556`).

### Status on the page

**What root writes and Desktop reads.**

- **`install.json`** (item 20): `schema`, `install_id` (random), `owner_uid`, `phase`, `step`, `install_pid`, `boot_id`, `script_sha`, `worker_url`, `net_base`, `ram_mb`, `cpus`, `disk_gb`, `ledger`.
- **`status.json`**: `schema`, `install_id`, `boot_id` (from `/proc/sys/kernel/random/boot_id`), `checked_at` (wall clock, for display), `checked_up` (the first field of `/proc/uptime`, which counts from boot and includes suspend), `gen`, and the guard's result `{state: ok|failed, reason}`. Also `tap: up|down|unreadable` as observed after the pass, `guest: running|stopped`, `stopped` (the marker), `host_rules: ok|failed`, `internet_ok_up` (the `/proc/uptime` reading of the last namespace-side egress lookup that worked, used for the egress IP only), `guest_internet_up` (the reading of the last pass whose 5 s `curl` run inside the guest over `guest_ssh` (`:720-726`) worked. It crosses the namespace `FORWARD` path, and it is guest-reported), `path {uplink, gateway, main_default, addrs[]}`, `cuts[]`, `last_cut`, `proof_running`, and `proof {checked_at, gen, ok, leak, earners, lines[]}`, where `earners` is the number of managed containers the proof saw.

**How Desktop reads it.** `internal/linuxvm/status.go` is one pure function from these readings to `securevm.Status`. Desktop caches only its own live call to the worker, for at most 10 s. A change of `boot_id`, `install_id`, `gen`, `guest` or `tap` drops that cache. Desktop sees a `guest` or `tap` change only after the next guard pass writes it. The whole status read is bounded by the client's 2 s deadline, so the page's 3 s poll (`frontend/src/main.ts:709-721`) never keeps an old green up for long.

**Freshness uses the boot clock.** Desktop reads `/proc/uptime` itself. With the same `boot_id`, the age of the file is its own reading minus `checked_up`. A wall-clock step, from NTP after resume or a dual-boot clock corrected at boot, cannot change that age. A negative age is a broken file and reads unknown. `internet_ok_up` and `guest_internet_up` are aged the same way.

The first row that matches wins.

| Reading | Page |
|---|---|
| not x86_64, no `/dev/kvm` character device, or no `/run/systemd/system` | Available false, with the reason |
| `/etc/systemd/system/cashpilot-vm.service` exists (it is world-readable) but no `/var/lib/cashpilot-vm-desktop` | Available false: "A Secure VM set up by the CashPilot server's script is installed here. Desktop leaves it alone." |
| `install.json` with another `owner_uid` | Available false: "A Secure VM for another user of this computer is installed here." |
| no `install.json`, no units, no Desktop directory | Installed false |
| `/var/lib/cashpilot-vm-desktop` without `install.json`, or `install.json` with `phase=removed` | Leftovers, with Undo |
| `phase=installing` and `install_pid` alive in this boot | Busy install, with `step` |
| `phase=installing` and the process gone, or `phase=removing` | Unfinished, with Undo |
| `script_sha` differs from the pin | UpdateNeeded: "Undo, then Install. Your earners' settings stay." |
| status missing, unparsable, unknown `schema`, older than 150 s on the boot clock, `checked_up` ahead of Desktop's own `/proc/uptime`, from another boot or another install | Fence unknown, Network unknown, with the reason |
| `stopped` | Off: "The VM is stopped." |
| fresh, `proof.leak` | Fence reprove-needed, with the FAIL lines |
| fresh, guard ok, `host_rules` ok, tap up, path matches, `proof.ok` and not `proof.leak` with `proof.gen == gen`, and `proof.earners > 0` whenever Desktop's live listing shows a managed container | Fence held |
| fresh, guard ok, `host_rules` ok, tap up, path matches, no such proof (including a proof with no earners once the listing shows one, or a listing that cannot be read) | Fence unproven: "checking the new fence" |
| fresh, tap down with a reason from the guard or `net-changed` | Fence cut, with the reason |
| fresh, tap unreadable, or guard failed with tap up | Fence unknown: "the guard could not cut the guest. Run `sudo cashpilot-vm stop`." |
| Desktop's own `main` default route or IPv4 address set differs from `path.main_default` or `path.addrs` | Fence unknown: "the network changed, the guard is checking" |

**Network** has three facts, each shown on its own line:

- **The worker answers:** Desktop's authenticated `GET /api/status` succeeded within the last 10 s.
- **Docker is ready in the guest:** that reply had `docker_available: true`.
- **Internet on the guest's path:** `guest_internet_up` is within 150 s on the boot clock. The namespace-side lookup does not count here, because it crosses `OUTPUT`, not the guest's `FORWARD` path.

Network is connected only when all three hold and the status is fresh, the guest is running, the tap is up, `host_rules` is ok and the path matches. It is off when the VM is stopped. Otherwise it is disconnected or unknown, with the reason.

**Changes** lists `cuts[]`, for example "cut at 14:02, drift repaired after an exact check". The page shows "checked N s ago".

Desktop reads `/proc/net/route` and the interface addresses to compare its own view with `path`. It is a second layer behind `net-changed` and does not depend on the netwatch unit running.

**Why 150 s.** The timer runs every 60 s with `AccuracySec=5` (`:888-897`). The proof runs in its own unit, so a slow probe never delays a guard pass. The server's 600 s allowance (`app/layers_ui.py:232`) was sized for a 5-minute push into the guest, and it is not used here.

**Cases that must not read held.**

- **QEMU crashes after the last write.** Network goes disconnected within about 12 s. That is the 10 s cache, then a live call that fails within its 2 s deadline. The fence is the namespace, which still drops with no guest, so Fence stays as proven. The next pass writes `guest: stopped`, and systemd restarts the guest (`Restart=on-failure`, `:872`).
- **A firewall change inside the namespace.** Only root can make one. The guard cuts within 60 s, then repairs it, records the cut and increments `gen`, so the page reads unproven until the next proof. If the guard itself dies, held drops at 150 s on the boot clock, whatever the wall clock does. This leaves a window of up to 60 s for a change that root software makes between passes. It is listed under Limits.
- **The guest's own fence field** (`app/worker_api.py:585`) is never read.
- **A failed host-rule repair** now cuts the tap, and the page says cut, with the reason.
- **A network change while the guard runs.** `gen` moves under `link.lock`, so the guard cannot raise the tap on the old rules.
- **After a reboot** `status.json` is missing until the first pass of `net-up`, so the page reads unknown. The guest has no proof of this boot yet, so the page reads unproven until the first proof after the guest is ready.
- **After suspend and resume** the status is stale until the next pass, and `net-changed` fires on the route change that resume causes.

### Verify

There is no request channel from the user to root in version 1. The guard proves the fence on its own after every change of `gen` and every 6 h, and held already requires a proof of the current `gen`.

Verify reads `status.json` and makes Desktop's own authenticated call to the worker. If a proof of the current `gen` is pending or running, it waits up to 120 s for it. Each result carries the `gen` it probed, so Verify never shows a run against other rules.

The possible outcomes are green, red with the FAIL lines, "not finished in 120 s, the guard may be busy", and "the VM is stopped". The proof steps come from `proof.lines`. The green steps are host, host-veth, namespace-gateway, lan-gateway, lan-device, tailnet, metadata and home-public-ip. The check steps are internet, gVisor, the guest's LAN fence, and "Desktop reaches the worker". `ProvedAt` is `proof.checked_at`.

The probe results come from inside the guest, so the page labels them "the guest reports". They prove the rules work on a guest that is not compromised. A guest that is already owned could fake them, but it cannot change the namespace rules, which root reads directly and compares exactly on every pass.

The red proof opens the fence on purpose, and the script itself says to run it only on a throwaway host (`:1727`). It runs in CI on every change to this code, per target. The page shows the red step as `n/a`, with "runs in CI on every change to the fence". This is a real difference from macOS, where the red proof runs at install.

### Placing an earner

**Which earners may go in.** The leaf package `internal/linuxvm/allow` holds exactly `earnfm`, `iproyal`, `packetstream`, `proxybase`, `proxylite`, `proxyrack`, `repocket` and `traffmonetizer`. It imports nothing of ours, so `internal/runtime` can use it.

- Each has `volumes: []` (for example `services/bandwidth/repocket.yml:42`), no devices, serial devices or GPU, no native mode, an active status, and a `mem_limit` of 256m or less.
- A test over the embedded catalog fails if a listed slug gains a volume, a device, a serial device, a GPU, `fence_gated`, `container_prohibited` or `guest.refused`, or becomes custom, manual-only or retired.
- This replaces `workerapi.KeepsIdentity`. That function checks only `CriticalVolumes` (`internal/workerapi/client_spec.go:419-421`), so it misses URnetwork's session JWT in an ordinary named volume (`services/bandwidth/urnetwork.yml:50-51`).

Everything else stays on this computer:

- Honeygain: `guest.refused: terms` (`services/bandwidth/honeygain.yml:244-250`).
- EarnApp: `container_prohibited` (`services/bandwidth/earnapp.yml:71`).
- Mysterium, Bitping, URnetwork and every other earner with a volume.
- The kryptex and srbminer GPU entries, and onocoy (serial device).
- The xmrig, unmineable and kryptex-xmr miners: they ask for `mem_limit: 3g` (`services/mining/xmrig.yml:21`, `unmineable.yml:32`, `kryptex-xmr.yml:27`), and the guest has 2048 MB (`scripts/cashpilot-vm:1378`).
- Desktop-only apps.

On Linux the Security list shows the allowlist only. It does not use the guest and `container_prohibited` filter at `app_securevm.go:44-58`. One line under the list says why the others stay here.

**The one-location gate.** Every Docker request Desktop makes goes through one constructor, `dockerClient` (`internal/runtime/runtime.go:1402-1426`). Every Docker client in the code comes from it, in the window and the `--daemon` helper alike. So the gate is a request hook that `dockerClient` adds with `client.WithHTTPRequestHook` on every branch (moby client v0.6.3, `client_options.go:427`). A wrapping `http.RoundTripper` does not fit this library. `WithHost` refuses any transport that is not an `*http.Transport` (`client_options.go:128-146`), and `FromEnv` calls it whenever `DOCKER_HOST` is set. The TLS branch works only because it passes a bare `*http.Transport` before `WithHost` (`runtime.go:1419-1423`). A hook sees the method, the path and the query, but never the body (`client_hook.go:15-43`). So the gate keys on names and on an inspect, not on the create body. It lives in `internal/runtime/securevm_gate_linux.go`:

- It reads `/var/lib/cashpilot-vm-desktop/install.json` on each request it gates. The gate is closed when the file exists and names this uid, in any phase but `removed`. An unreadable or unparsable file closes it too. A missing file, `phase=removed` or another `owner_uid` leaves it open.
- While closed, it refuses `POST /containers/create` when the `name` query matches the name part of the host-copy predicate (see "Before the command is shown"). Every name Desktop gives a container derives from `containerName(slug)` (`runtime.go:1535`).
- It refuses `POST /containers/{ref}/start`, `/restart` and `/unpause` when an inspect of `{ref}` matches the whole predicate, by label, name or image, or when that inspect fails. Several paths start by ID (`runtime.go:691`, `setaside.go:120`, `lanfence.go:563`), so the path alone is not enough. The inspect is a `GET` on the same client, which the hook lets through.
- The refusal is `ErrInSecureVM`: "runs in this computer's Secure VM". A name that only looks like a host copy, for example a custom slug that starts with `repocket-`, is refused too. That fails closed.
- A create the gate lets through can still be an earner, for example a custom service that uses an allowlisted image under its own slug (`runtime.go:1497`). Its start is refused through the image. Docker's restart policy never starts a container that has never run, so it stays created and stopped.
- `POST /containers/{ref}/update` is not gated. It can set a restart policy (`fence_gated_start.go:357`), but it starts nothing. The install requires zero host copies, and the gate refuses every later start, so no host copy exists for a policy or a daemon restart to act on.
- So every host path meets it without a call of its own. That covers `DeployWallet` and its extra copies (`internal/services/manager.go:553`, `:608`), `DeployRouted` (`routes.go:220`), `DeployProxied` and `StartProxied`, proxy recovery in `startDownCopy` and `restartStuckProxied` (`proxies.go:932`, `auto_restart.go:199`), `Start`, `Restart`, copies, auto-restart, `StartFailedStarts` (`failed_starts.go:49`), `Restore`, `RecoverSetAside` and the set-aside put-back (`setaside.go:80`, `:213`), the fence-gated start (`fence_gated_start.go:293`), the LAN fence's reattach (`lanfence.go:548`), and a joined server's deploy through `handleWorkerAction` (`worker_api.go:760`).
- It keys on the root-written file, not on SQLite. A second `CASHPILOT_DESKTOP_DATA_DIR` (`internal/config/config.go:719-722`), a crashed helper or a missing row cannot open it.

Docker itself restarts containers with `unless-stopped`, which Desktop sets on every earner (`runtime.go:1831-1836`). Those restarts never pass through Desktop. That is why the install starts from an empty list of host copies. A host copy can still appear between Desktop's list and root's first write of `install.json`. The first Desktop process that reads an `install.json` for this uid with a new `install_id` lists host copies once more, with the same predicate on the same engines. That is the window's status poll or the gate in the `--daemon` helper, whichever comes first. It removes any host copy that Desktop made, keeps its settings, and says so in Changes. It names any other host copy there instead. While no Desktop process runs, nothing is placed in the VM, and Place refuses while a host copy exists. So Desktop never runs the earner in both places.

The guarantee covers every Desktop process of this version for this owner uid, in every data dir. A Desktop binary from before this change that still runs has no gate. Limits names that case. Another user of the computer has their own accounts, and their Desktop reads the VM as another user's. An unfinished install keeps the gate closed until Undo, and the page says so on each allowlisted row.

**Into the VM** (`Place(slug, "vm")`). Placement is VM-first only, with no question asked and no form shown.

1. Desktop takes `secureVMPlaceMu` (`app.go:85-88`) and the slug's deploy lock (`app.go:1644-1662`).
2. It refuses in each of these cases, with the reason in the row:
   - A host copy of this slug exists, in any state, on any engine Desktop can open, or a list cannot be read: "Runs on this computer now. Remove it here first." The list and the predicate are the ones under "Before the command is shown". On Linux this check replaces `deployedHere` (`worker_api.go:752-758`), which reads SQLite. On Linux, `SecureVMPlace` returns before the `StopService` at `app_securevm.go:131`, so nothing on the host is ever stopped.
   - Its settings are not saved: "Save its settings on its page first."
   - The VM is not running, Fence is not held, or Network is not connected.
3. `GET /api/status` gives the worker's `client_id`. `DeployState(slug)` (`internal/workerapi/client.go:167-193`) must be `Checked` and say `NoContainer`. If another container is there, Desktop refuses and names it. It never replaces a container it did not record, and the lead path's approval logic (`lead_workers.go:333-345`) is not used.
4. Desktop builds the spec with `workerapi.BuildDeploySpec` (`client_spec.go:58`) from the stored settings, for `amd64`, with `DeviceName(prefix, client_id, 0)`.
5. Desktop writes `securevm_placements(slug, state=deploying, install_id, sent_at)`.
6. Desktop sends `DeployChecked` (`client.go:236`) with `expected_container: "none"` and never `replace_existing`. The worker refuses a replacement in its target comparison (`app/orchestrator.py:1705-1706`).
7. On success the record becomes `placed` with the container id. A structured pre-create refusal deletes it: the codes `critical_volume_mount`, `step_up_rejected` or `deploy_target_changed` (`client.go:378-382`, `app/worker_api.py:3208`, `:2164`, `:2562`), or a 422 request-validation error, which comes before the handler runs. Anything else keeps `deploying` and returns `securevm.MayStillRun`. That includes a bare 403, because the worker also answers 403 when the socket proxy refused a create or start, after a rollback (`app/orchestrator.py:2798-2803`). It also includes a 500, because a rollback can fail to remove a container (`app/orchestrator.py:2383-2396`) and the client does not mark a plain 500 as unknown (`client.go:413`).

**Out of the VM** (`Place(slug, "host")`) removes the earner from the VM. It does not start it here.

1. The record becomes `removing`.
2. Desktop sends `DELETE /api/containers/{slug}` with a new typed call that returns the status and the body. The existing `Command` discards the body (`client.go:255-259`). Only a 200 with no `proxied_error` counts as done.
3. The record is deleted only when the DELETE is done and a checked `DeployState(slug)` says absent. A 404 is not enough, because the worker returns 404 for any `ValueError` (`app/worker_api.py:3486-3487`).
4. The page shows the earner as running nowhere. It can return to this computer only after Undo.

**Reconcile.** On each live listing, Desktop updates the records:

- A `deploying` record whose slug the guest shows becomes `placed`.
- An allowlisted `cashpilot-<slug>` container in the guest with no record gets a `placed` record. A deploy that finishes late, after a removal, therefore shows up again.
- A `deploying` record stays until the guest shows the container, a known refusal arrives, or the VM is gone. No timer releases it. The worker's deadline counts from when it received the request, and Docker work can run past it (`app/constants.py:85-92`). "Try again" sends one more checked deploy with `expected_container: "none"`. Docker allows one container per name, so the guest never holds two.

The records are bookkeeping for the page. Releasing one can no longer let an earner run twice.

### Undo

Undo deletes the VM's earners. It does not bring them back here.

1. The dialog lists the earners in the VM: "These stop and are deleted with the VM. Their saved settings stay, and you can deploy them on this computer later." It also lists the ledger's kept items.
2. `pkexec` runs the wrapper's `remove`, or the user runs the printed `sudo` line. The page shows `{removed, kept, left}`.
3. `install.json` reaches `phase=removed` only once the disk is gone and no guest process is left. That opens the gate. Desktop then clears every record. It also clears them when `install.json` carries another `install_id`. If `left` is not empty, the page shows Leftovers with Undo again.

There is nothing to revoke and nothing to retire. Desktop holds no copy of the key, remove deletes `worker.key`, the guest key goes with the disk, and there is no fleet row. A host without Docker is fine, because nothing returns to the host. Stop is the way to pause without deleting.

### Changes in Desktop

1. `securevm_other.go:1` changes from `//go:build !darwin` to `//go:build !darwin && !linux`. A new `securevm_linux.go` (`//go:build linux`) defines `goos`, `newSecureVMEngine` (the `linuxvm` engine) and the `runMacVMMain` stub (`securevm_other.go:13-21`).
2. `internal/securevm/securevm.go`:
   - Add `NetUnknown = "unknown"` next to `:20-23`, because unknown is never shown as a no.
   - Add `NoScreen bool`, which hides "Open the VM's screen", Sign in and the signed-in state. macOS and Windows keep the zero value.
   - Add `AdminCommand string`: a command the user must run as administrator, shown with a Copy button.
   - The `Platform` comment (`:43`) adds `"linux"`. `Blocked` stays nil, which reads unknown.
3. A new package, `internal/linuxvm`:
   - `pins.go`: the embedded script, its SHA-256, the commit and `WORKER_IMAGE`.
   - `status.go`: the readings and the pure mapping.
   - `client.go`: the proxy-less, device-bound client with its 2 s deadline for reads and the deploy and removal timeouts for writes, the key read fresh on each call, the typed DELETE, and strict checks on size, status, ids and names.
   - `root.go`: the install command, the `pkexec` call and the `sudo` text.
   - `allow/`: the allowlist.
   - `engine.go`: Install lists host containers, shows `AdminCommand` and polls `install.json`. OpenScreen returns "not on Linux". Start and Stop go through the wrapper.
4. `app_securevm.go`:
   - `secureVMApps` (`:35-60`) lists the allowlist on Linux.
   - `SecureVMPlace` (`:118-151`) on Linux takes `here` from the engine's host-copy check, not from `deployedHere` (`:129`). It refuses `here && vm` before the `StopService` at `:131`, and never calls `StartService` after `host`.
5. `internal/runtime` gets the gate. `internal/store` gets the table `securevm_placements(slug PRIMARY KEY, state, install_id, sent_at, container_id, updated_at)`, migrated like the other tables. `internal/services` does not change.
6. `frontend/src/render/securevm.ts`:
   - With `noScreen`, it hides the screen button (`:186`), Sign in (`:222-224`) and the signed-in part of the state line (`:220`).
   - The install block (`:266-269`) shows `AdminCommand` with Copy.
   - The macOS licence line gets a Linux form, and so do the words that name pf, softnet, Bonjour and Tart. `Platform` picks the form. This applies to every locale under `frontend/src/locales/` and to the `go.securevm.*` keys.
7. These stay untouched: `fleet_server.go`, `lead_workers.go` (`leadOnlyError` at `:96-104`, whose hub-off return is at `:101`), `workerFor`, `SetFleetDeviceIssuedKey` (`internal/store/fleet_commands.go:42`), `SweepStaleFleetDevices` (`internal/store/store.go:1055`) and the heartbeat decoder (`fleet_server.go:65-87`). The guest sends no heartbeat. Its earners' state comes from the live `GET /api/containers`, and any error reads unknown, never no.

## Limits

- **x86_64, a usable `/dev/kvm` and systemd only.** The script refuses aarch64 and non-systemd hosts (`:1082-1089`). Unraid, Flatpak and Snap builds are not offered. One Secure VM per computer and one owner uid. It cannot coexist with a server-mode install.
- **Placement is VM-first only.** There are no moves of earners that run here and no return on Undo. While the VM is installed, Desktop runs the eight allowlisted earners only in it. No earner that keeps data, no GPU, USB or miner earner, no desktop-only app, no screen and no Sign in.
- **A full-tunnel VPN or a tailscale exit node carries the guest's traffic.** The guard follows the kernel's own path, so the earners then leave through the tunnel. The page names the uplink.
- **A userspace TUN proxy as the uplink decides where the guest's connections go.** Clash or sing-box in TUN mode ends each TCP connection and opens its own. The fence cannot see that second hop. The page names the uplink.
- **The gate covers Desktop's own Docker client, in this version.** A container started outside Desktop, with the docker CLI, an exported compose file or a CashPilot server worker on the same daemon, is not refused. Place refuses while one exists on an engine Desktop can open. A host copy on an engine Desktop cannot open is not seen. A Desktop binary from before this change that still runs has no gate, for example a `--daemon` helper left running after a tarball update (`internal/bgservice/agent_linux.go`).
- **No red proof on the user's computer.** It runs in CI on every change, and the page says so.
- **No on-demand self-test.** Proofs run on every change of `gen` and every 6 h.
- **An admin password on every Start, Stop and Undo,** because the default `pkexec` action does not remember it. Minimal desktops with no polkit agent get a printed `sudo` line instead.
- **The first install is a copied command, not one click,** on the tarball and on the AUR package alike.
- **A fixed size.** 2048 MB RAM, 2 CPUs and a 20 GB disk that grows as used (`:1378`). Updates are Undo, then Install.
- **Gaps that remain.** The page shows each of them:
  - A namespace change made by root software between guard passes can read held for up to 60 s. The guard then cuts. Only root can change the namespace.
  - After a network change, the guest can briefly reach the new network's public IP (hairpin) or a newly routed public subnet. This lasts from the kernel's route change until `net-changed` cuts it, about 1 s. Private, CGNAT and link-local ranges are always dropped, and the output-interface rule holds throughout. The fresh egress lookup takes up to 15 s with the guest cut. The page reads cut or unknown in that time, never held.
  - If netwatch is not running, the guard's next pass, within 60 s, plays the same role.
  - The home's public IP can change without any route change. Then the old cache is used for up to 120 s, as in server mode.
  - Docker re-inserts its own `FORWARD` jumps ahead of ours when its daemon restarts. Until the guard puts ours first again, within 60 s, a host container can open a connection to `VN_IP:8081`. The bearer still stops it with 401.
- **The worker without a UI is a less-used path.** Each allowlisted earner still needs one real run under `runsc-hostnet` in the guest. The eight providers' terms must be read for VM clauses before release, and any refusal goes into the catalog as `guest.refused`. `iproyal` and `traffmonetizer` carry `proxy_prohibited` (`iproyal.yml:92`, `traffmonetizer.yml:65`). A VM on the same home line is not a proxy, but this must be confirmed. No signup URL changes, so the referral codes stay as they are.
- **Packet counts are not shown.** `Status.Blocked` stays unknown.
- **The CI substrate.** GitHub's hosted `ubuntu-latest` with `/dev/kvm` is the only CI substrate. If it goes away, the jobs move to a self-hosted x86_64 runner, never to Apple silicon. Apple silicon has no x86 hardware virtualization, so an amd64 guest under KVM cannot run there.

## How we test it

Each test names the change that turns it red.

**CashPilot unit tests** (pytest, sourcing the script with stubs as `tests/test_cashpilot_vm.py:40-56` does):

- **The Desktop render.** It has no `cpvm:ui`, the exact `worker-dnat` line with `-s VH_IP/32`, no `CPVM-PRE` or `CPVM-OUT`, and the `CPVM-FWD` order of item 9 with `-o <uplink>`. A public route in a second table becomes a namespace drop. A golden file keeps the rest of the server render byte-equal to today's.
- **The override and the seed.** Both worker services name the same `WORKER_IMAGE` with `@sha256:`, and `CASHPILOT_UI_URL=` is empty. The Desktop seed names no `cashpilot-vm-ask`, no `/run/cashpilot-vm` and no `CASHPILOT_PROXY_BIND_MOUNTS`. Putting back the provisioner's `systemd-tmpfiles` line alone fails it.
- **The status file under `umask 077`.** The directory is 0755 and the file 0644. Today's `RUN_DIR` path fails it.
- **The egress cache and `net-changed`.** A changed stub of `ip route`, `ip rule` or `ip addr` forces a lookup and calls `link_cut`. The same inputs use the cache, which is the control.
- **The generation race.** A stub `link_connect` that runs `net-changed` just before it leaves the tap down and the guard renders again. Removing the `gen` check under `link.lock` lets the tap up.
- **A cut is a proven cut.** With `ip netns exec` stubbed to fail, `link_cut` calls `systemctl stop` and reports cut only once the stubbed `MainPID` is 0. Today's code reports cut at once.
- **Full readback.** A live save equal to the stored scratch-namespace save passes, in iptables' own option order. That is the control: a check that compares the render text verbatim fails it. A save that differs in one match, with equal comments and counts, fails `ns_filter_matches`. Today's code passes it.
- **An install without a tty.** The full argv, `install --desktop --owner <uid> --ref <40-hex> --yes`, under `setsid` with stdin from `/dev/null` and the heavy steps stubbed, never reads `/dev/tty`. `worker.key` is 0400 and owned by the owner. The proof: deleting the Desktop branch that skips the key prompt makes it die there.
- **The prefix.** A `10.0.0.0/8` route and a `10.213.0.0/24` route are accepted, because each covers the whole /29. A `10.213.0.4/30` route picks `10.214.0`. All three taken refuses and names the route.
- **The wrapper.** `start`, `stop` and `remove` run the stub with exactly `start`, `stop` and `remove --yes --json`, which is the control. `verify --prove-red`, `remove extra`, an empty argv and `install` exit 2. No `/var/lib/cashpilot-vm-desktop` exits 3. Deleting the argument-count line lets `remove extra` through. A half-finished install with only `install.json` is removed through the wrapper.
- **The ledger.** With `ip_forward_was=1`, `kept` never mentions forwarding. A package the stubbed manager reports as installed before is not recorded. A user and a firewalld entry that existed before are not deleted, `leftovers` does not list them, and remove deletes the wrapper, `$BIN` and the directory. A stub unit that cannot be deleted keeps all three and `install.json` at `phase=removed`, and a second remove reads the ledger from it.
- **Proof rules.** A host target without a live canary makes the verdict red. One live target that stays blocked in the red run makes `--prove-red` fail, which today's any-one rule (`:1743`) does not. `namespace-gateway` answers in the red run. One earner without `table ip cashpilot` is a FAIL, and an unreadable count is a FAIL. With zero earners it is a note. A guard pass whose count read fails after a count of 0 moves `gen`. In Desktop mode the red run inserts the `CPVM-FWD` accept, and a target routed off the uplink answers. A proof whose `gen` moved during the run writes no result.
- **The guard.** With `$STATE/leak` or `$STATE/stopped` present, the pass leaves the tap down. A failed `host_rules_ensure` in Desktop mode calls `link_cut`.

**CashPilot KVM end to end** (a new workflow on `ubuntu-latest` with `/dev/kvm`, on PRs that touch `scripts/cashpilot-vm` and nightly). Each negative step has a positive control on the same path. Steps that edit rules by hand stop the guard timer first and start it after.

1. `install --desktop --owner <test uid> --ref <this commit> --yes`.
2. As that user, the key gets 200 from `VN_IP:8081/api/status` and no key gets 401. Inside the guest, `printenv CASHPILOT_UI_URL` is empty and the worker logged "No CASHPILOT_UI_URL".
3. A container on the host's Docker bridge times out on `VN_IP:8081`. The control is the same container reaching `https://deb.debian.org`.
4. A second namespace acts as a LAN peer, with a route to `10.213.0.0/16` through the host and a test accept for its traffic in `FORWARD` after our jump.
   - 4a: two test accepts ahead of `CPVM-FWD`, one `-s <peer>` and one `-d <peer>`, bypass the host layer in both directions. The peer still times out, which shows the namespace's `-s` alone.
   - 4b: with the namespace's `worker-dnat` swapped for one without `-s`, the peer times out, which shows the host drop alone.
   - The control: the 4a accepts and the 4b swap together. The peer gets 401 from the worker over the same interfaces and destination. Each of 4a and 4b differs from this control by one layer.
5. `status.json` shows guard ok with `proof.gen == gen`.
6. `--prove-red`: every live target answers, `namespace-gateway` included. Then the next run is green again.
7. `ip netns exec cashpilot-vm iptables -I FORWARD 1 -j ACCEPT`: within 70 s the tap was seen down, `cuts` grew, `gen` moved and the journal says DRIFT. Then it recovers and re-proves.
8. A dummy link with a public /24: `net-changed` cuts within 2 s, then a rewrite and a fresh proof of the new `gen` follow.
9. A policy rule sends a public test prefix through a second dummy link. A host DNAT rewrites another public test address to the peer namespace. The guest reaches neither. The controls: the host itself reaches both.
10. A lab earner with no volume is deployed, and `table ip cashpilot` is deleted in the guest. The next proof is red.
11. `remove --json`: `leftovers` is empty, `/var/lib/cashpilot-vm-desktop` is gone and `kept` matches the runner's forwarding before the install.

Two broken-render variants run, one without the `-s` and one without the host drops. The first must fail step 4a and the second step 4b.

The release lab runs on the five distros the script was tested on. It adds two cases, each with a guest-side internet positive control. One is Fedora with firewalld running. The other is a WireGuard full-tunnel VPN that reconnects while the VM runs.

**Desktop unit tests** (every PR):

- **`TestStatusNeverHeld`.** One all-good reading must map to held. That is the positive control: a mapping that always says unknown fails it. A generated loop flips one field at a time to its failing value. The fields are: stale, `checked_up` ahead of the boot clock, another boot, another install, another owner, stopped, guard failed, tap down, tap unreadable, host rules failed, no proof, a proof of another `gen`, a leak with `ok` still set, a proof with no earners while the listing shows one, a listing that cannot be read, a path mismatch, an unknown schema. None may read held. Cut appears only with tap down and fresh. Because each negative row changes one field, deleting any check turns its row red.
- **`TestGateRefusesEveryHostStart`.** It points `DOCKER_HOST` at the e2e fake daemon (`internal/runtime/copies_docker_test.go:14-23`) and writes an `install.json` for the test uid. It drives each mutation entry by name: `Deploy` with copies, `DeployRouted`, `DeployProxied`, `StartProxied`, `RestartProxied`, `Start`, `Restart`, `StartCopy`, `RestartCopy`, `RestoreState`, `RecoverSetAside`, the set-aside put-back, the fence-gated start, the LAN fence's reattach, a joined server's deploy through `handleWorkerAction`, and the automatic paths `startDownCopies`, `restartStuckProxied`, auto-restart and `StartFailedStarts`. For `repocket`, no create, start, restart or unpause may reach the fake daemon. Three seeded containers are refused at start: one with compose labels and no runtime label, one named `cashpilot-repocket-2` with no labels, and a custom slug that runs repocket's image. The control: with no `install.json`, or with `phase=removed`, the same calls reach it. An unparsable file refuses, another owner allows, and a non-allowlisted slug passes. The hook is checked on the unix, tcp and TLS branches of `dockerClient`, and a client built on each still reaches the fake daemon.
- **`TestOneDockerConstructor`.** A source scan fails if `client.NewClientWithOpts` appears outside `dockerClient` and the Windows-only probe (`engine_local_windows.go:17`). Adding one fails it.
- **Placement.** A 500, a bare 403 and an Unknown error leave `deploying` and return `MayStillRun`. A `critical_volume_mount` refusal deletes the record. A deploy that takes longer than 2 s still succeeds, so a read deadline on the write would fail it. A DELETE answered 200 with a `proxied_error` keeps `removing`. A 404 while `DeployState` still shows a container keeps it. An empty or failed `/api/containers` never deletes a record. A host copy of the slug in any state refuses Place, including one with compose labels and no runtime label, and so does an unreadable list. Reconcile adds a record for an unrecorded guest container.
- **`TestAllowlistIsStateless`.** It runs over the embedded catalog. Its own negative case adds `urnetwork` and `xmrig` and must fail.
- **`TestClientIgnoresEnvProxy`.** It runs in a fresh child process whose environment sets `HTTP_PROXY` to a recording server from the start, because Go reads the proxy variables once (`net/http/transport.go`). The target is `VN_IP:8081`, which is not loopback. The VM client never reaches the recorder. The control: the default `workerapi` client in the same child does.
- **`TestClientNeedsVeth`.** Without `cpvm-host`, the dial fails before any byte is sent.
- **`TestKeyNeverInArgv`.** Every root call's argv is `[pkexec, wrapper, verb]` only, and the key and its path never appear.
- **`TestEmbeddedScriptMatchesPin`.** One flipped byte fails it. `GOOS=linux go vet ./...` fails on the old build tag, because `newSecureVMEngine` would be defined twice.

**Desktop lab CI** (a new job, `linuxvm-lab`, on `ubuntu-latest` with `/dev/kvm` and `-tags linuxvmlab`, on PRs that touch `internal/linuxvm`, the gate, placement or the pin):

1. With a host `repocket` running, Install shows no command. After Desktop removes it, a Go test builds the exact install command the page prints and runs it with `sudo -n`.
2. `engine.Status` reaches Installed with Fence held.
3. Place `repocket` with dummy settings. The guest shows the container.
4. A host `Deploy` of `repocket` gets `ErrInSecureVM`, and so does a host `Deploy` from a second `CASHPILOT_DESKTOP_DATA_DIR`.
5. The wrong-route test. A policy rule sends `VN_IP` through a dummy link while `VH_IP` stays on `cpvm-host`. The VM client still gets 200, and a counter on the dummy stays at 0. The control: a client without the device binding sends on the dummy.
6. Place `host`. `DeployState` says absent and the record is gone.
7. Break the fence in the namespace. Status must leave held within 150 s. This step proves the job can fail.
8. Undo. `Left` is empty, the records are cleared, and a host `Deploy` of `repocket` works again.

The job needs no GUI and no listener. It drives the engine directly.

## The order of the work

1. GeiserX/CashPilot: the Desktop mode of `scripts/cashpilot-vm` with its unit tests, and the fixes to server-mode issues 1 to 4.
2. GeiserX/CashPilot: the KVM end-to-end workflow, with its broken-render variants.
3. This repository: this note.
4. This repository: `internal/linuxvm` without placement, `securevm_linux.go` and the build tag, `NetUnknown`, `NoScreen` and `AdminCommand`, and the Linux page and strings in every locale. Tests: status, client, argv and pin.
5. This repository: the gate in `internal/runtime`, the allowlist, the placement table, Place and Undo, with their tests.
6. This repository: the `linuxvm-lab` CI job.

Each step is one pull request. Nothing is released until the owner says so.

## Open questions

- Version 2 could move earners that already run here into the VM, and bring them back on Undo. Is that worth the move lock it needs?
- A custom polkit action with `auth_admin_keep` would cut the password prompts for Start and Stop, at the cost of one policy file to write and remove. Should we wait for user feedback?
- Should Verify be able to ask for a fresh proof? That needs a request channel from the user to root, which version 1 avoids.
- Once the AUR package ships with a root-owned binary, should Desktop offer `pkexec` for the first install too?
- A bigger guest at install would let the three RandomX miners in. Should the page offer a size choice?
