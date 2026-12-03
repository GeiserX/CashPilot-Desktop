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
- **The fence is the server's, made stricter.** The guest's network lives in its own network namespace. A guard checks the whole namespace every 60 s and cuts the guest on any change. In Desktop mode the guest can reach the internet and nothing else. It has no hole toward the host or the LAN.
- **Desktop calls the guest's worker directly.** It uses the existing `internal/workerapi` client at the namespace's veth address (`VN_IP`, by default `10.213.0.6:8081`). It authenticates with a key that root makes at install. So Desktop needs no VM listener, no TLS pin, no fleet row, no issued key, no hub-switch bypass and no heartbeat decoder change. The worker code does not change.
- **Root is asked for twice.** The first install is one command the user copies and runs with `sudo`. After that, Start, Stop and Undo go through a root-owned wrapper that takes exactly one word, run with `pkexec` under the default admin prompt. Verify and Status need no root.
- **The page says "held" only when that is proven.** Status comes from a file that the root guard writes on every pass. It reads held only when all of these are true: the file is fresh and is from this boot and this install, the guard saw an exact match, and the network has not changed since. The last green self-test must also have probed exactly the rules in force now.
- **Placement is VM-first and create-only.** Eight stateless bandwidth earners, named in an allowlist, can be deployed into the VM from their saved settings. Nothing is moved, and nothing in the guest is ever replaced. A placement record in SQLite, checked by every host deploy and start path, keeps each earner in one place.
- **Undo deletes the VM's earners and keeps their settings.** It reports `{removed, kept, left}` from a ledger the install wrote.

There is one fence implementation for both products. The Desktop-mode changes land in GeiserX/CashPilot with tests, and Desktop embeds a pinned copy of the script. Version 1 gives the user less than macOS on purpose. Each cut and its reason is under Limits.

### Why not something else

- **The guest heartbeats to a Desktop listener on the veth.** It needs a hole from the guest into a host process, a bypass of the hub switch and a fleet row with an issued key. It also needs a TLS pin, so that a local process cannot squat the port while Desktop is closed. It also needs a new worker release and new heartbeat fields. Reversing the direction removes all of them.
- **A root request socket.** A socket-activated root service would take one-line requests from Desktop and reach the guest over the script's `guest_ssh`. It would have no network path at all and live status. But it adds a root bash request parser that any process of the owner uid can reach with no password, and that includes remove. A one-word wrapper behind the admin prompt is a smaller root surface.
- **virtio-vsock or a 9p share between host and guest.** AF_VSOCK skips the namespace's netfilter in both directions, so it would need a second fence. A 9p or virtiofs share gives the guest kernel a file server on the host. The macOS design turned shared folders off for the same reason ([secure-macos-vm.md](secure-macos-vm.md)).
- **Moving earners that already run here into the VM and back.** A move keeps a host copy that a background loop or a joined server can restart. It also needs a move lock that outlives restarts, and it loses any identity the earner kept. Version 1 places new copies only. Moves can come later on the same placement record.
- **A custom polkit policy.** A policy file can be widened by mistake and can be left behind after remove. The default `org.freedesktop.policykit.exec` action asks for the admin password every time, which is enough for three verbs.
- **Linux desktop builds of earners in a guest with a screen.** Most desktop-only earners have no Linux build. Those that have one would need a display stack, a "signed in" reader and a VNC path. The Docker earners that Linux users run would gain nothing from it.
- **A Windows guest under KVM.** It needs the user's Windows ISO and licence key, about 6 GB of RAM and a new fence. That is the Windows Secure VM's job, on a Windows host.
- **A Go rewrite of the script.** The script is proven on five distros and has its own tests and recorded lab traps. A rewrite would fork it, and each fix would then land in one product only.

## How it works

### The network path

There is one path, and it runs from Desktop to the guest's worker. The guest has no path to any host or LAN address.

**Desktop to the worker.** The script's `net_up` already gives the host a connected route to the veth /30: `VH_IP` (`.5`) on `cpvm-host` and `VN_IP` (`.6`) in the namespace (`scripts/cashpilot-vm:169-178`, `:356-382`). Inside the namespace, `cpvm:worker-dnat` already sends `VN_IP:8081` to `GUEST_IP:8081` (`:278`). `cpvm:worker-in` lets it through (`:295`), and `cpvm:worker-snat` rewrites the source to the tap's address (`:283`). Desktop dials `http://VN_IP:8081` with `workerapi.Client` (`internal/workerapi/client.go:121-128`). It uses `GET /api/status`, `GET /api/containers`, `GET` and `POST /api/containers/{slug}/deploy-checked` and `DELETE /api/containers/{slug}` (`app/worker_api.py:3011`, `:3033`, `:3077`, `:3117`, `:3406`). The guest's compose keeps publishing 8081 on all of the guest's addresses (`CASHPILOT_WORKER_BIND_ADDR=0.0.0.0`, `scripts/cashpilot-vm:1245`). The DNAT needs that.

**The worker runs without a UI.** The guest's worker gets an empty UI URL. Then it starts no heartbeat or activity loop (`app/worker_api.py:1515-1522`) and never enrols, so `_worker_key` stays unset. `_active_key()` returns `CASHPILOT_API_KEY` (`app/worker_api.py:360-362`), which `_verify_api_key` accepts (`:374-392`). `/api/health` is not degraded without a UI (`:4037`, `:4055`). The guest's LAN fence still works, because a worker with no UI treats its list of fleet exits as empty, not unknown (`app/lan_fence.py:661`).

There is one trap here. The base compose sets `CASHPILOT_UI_URL=${CASHPILOT_UI_URL:-http://server-a:8080}` (`docker-compose.worker.yml:148`). `:-` replaces an empty value as well as a missing one, so leaving the variable out of `.env`, or setting it empty there, gives the worker `http://server-a:8080`. `cleartext_allowed` accepts a dotless name (`app/cleartext.py:73`), so the worker would then send its bearer to whatever `server-a` resolves to. Desktop mode therefore sets `- CASHPILOT_UI_URL=` with an empty value in the guest's `docker-compose.override.yml`, which wins over the base file. A unit test checks the rendered line, and the KVM test reads the variable inside the running worker.

**The key.** Root generates a 256-bit key at install (`head -c 32 /dev/urandom`, base64url, which fits the charset the script already checks at `:1464`). Root writes it in two places. The first is the guest's `.env` through the cloud-init seed, which is deleted after first boot (`:1510`). The second is `/var/lib/cashpilot-vm-desktop/worker.key`, mode 0400, owned by the install's owner uid. It is not the fleet key. Desktop keeps no copy and reads the file on each call.

**Why a LAN peer or a host container cannot reach the worker.** Three layers, each enough on its own:

1. In Desktop mode the host has no DNAT. The server mode's `CPVM-PRE` and `CPVM-OUT` chains use `--dst-type LOCAL` (`:477-478`), which let any LAN peer reach the worker port. They are not created.
2. The host's `CPVM-FWD` drops its accept for the DNAT (`:482`) and ends with `-o cpvm-host -j DROP`. Only the guest's outbound traffic and the replies to it pass (`:479-481`). This also stops a host Docker container, whose traffic is forwarded and which Docker's masquerade would otherwise rewrite to source `VH_IP`.
3. The namespace's `cpvm:worker-dnat` gains `-s VH_IP/32`, so only connections that start on the host are translated. A forwarded packet keeps its LAN source, because `CPVM-POST` masquerades only `! -o cpvm-host` (`:476`). A packet aimed at `VN_IP` itself meets the namespace's `INPUT` policy DROP (`:286-290`).

**Why a local process cannot get the bearer.** No unprivileged process can answer for `VN_IP`. It is not a host address, and only root sets routes and addresses. Desktop sends the bearer only to the `worker_url` in the root-written `install.json`, never to an address the guest reports. The client is built for this one target:

- `Transport.Proxy` is nil. The default client (`internal/workerapi/client.go:343-350`, a bare `&http.Client{}`) honours `HTTP_PROXY`, and `10.213.0.6` is not loopback, so without this the bearer would go to the user's environment proxy. The same leak exists today for fleet workers. That fix is a separate small PR.
- The dialer binds its source to `VH_IP` (`LocalAddr`) and refuses any address but `VN_IP:8081`. When the veth is gone (the VM was removed, or `net-up` has not run yet), the bind fails and nothing is sent. Without this, a request to `10.213.0.6` would follow the default route to the LAN or the ISP, with the bearer in clear text.

Another local user can open a TCP connection to `VN_IP:8081`, but cannot read the 0400 key and so gets 401 on every route that matters.

**Why the guest cannot reach the host or the LAN.** Desktop mode does not emit `cpvm:ui` (`:296`). Every `10.0.0.0/8` address, `VH_IP` included, then hits the `rfc1918-10` drop (`:60-72`). The other private, CGNAT, link-local and metadata ranges are dropped the same way, and so are every host address, the connected public subnets and the home's public IP (`:303-313`). The only accept from the tap is `cpvm:internet` (`:314`). The host's `CPVM-IN` has no UI accept (`:486-488`). It accepts replies on `cpvm-host` and drops everything else.

**IPv4 forwarding on a laptop without Docker.** `host_rules_ensure` turns on `net.ipv4.ip_forward` (`:504-506`). On a host where it was off, the laptop could then route for LAN peers, for example into `tailscale0`. In Desktop mode, the install can be what turns forwarding on while the filter `FORWARD` policy is ACCEPT. Then the install also sets the policy to DROP and writes both changes to the ledger. Our `CPVM-FWD` jump still passes the guest's traffic. Docker sets the same policy when it turns forwarding on.

**What an escaped earner gets.** An earner that escapes gVisor and owns the guest can command its own worker, which it owns already. The key opens nothing on the host. Desktop treats every reply as untrusted: bodies are capped at 1 MiB (`internal/workerapi/client.go:306`), and container names must equal `cashpilot-<slug>` (`client.go:225-232`). Desktop never reads fence state from the guest. The worker's own `secure_vm` report (`app/worker_api.py:583-609`) is not used.

### Root

Desktop never asks for root on Linux today. It prints a command for the user instead (`internal/runtime/engine_state.go:169`). The Secure VM needs root for install, start, stop and remove.

**The first install** is one command the page shows with a Copy button. Linux ships as a tarball the user can write (`.github/workflows/desktop-release.yml:347`). An AUR package that installs the binary to `/usr/bin` is prepared but not submitted (`packaging/aur/cashpilot-desktop-bin/PKGBUILD`, `CHANGELOG.md:220`). Desktop never runs `pkexec` on its own binary. A root prompt for a file the user can change would hand root to whatever changed it. Version 1 uses the printed command for the tarball and the package alike.

Desktop embeds the pinned script, with its SHA-256 as a Go constant. It writes the script to `~/.cache/cashpilot/cashpilot-vm-<sha>` and shows:

```sh
sudo sh -c 'set -e && d=$(mktemp -d) && trap "rm -rf \"$d\"" EXIT && cp -- "$1" "$d/cashpilot-vm" && echo "$2  $d/cashpilot-vm" | sha256sum -c --quiet - && bash "$d/cashpilot-vm" install --desktop --owner "$3" --ref "$4" --yes' sh '<cache path>' '<sha256>' '<uid>' '<commit>'
```

Root copies the file into a root-only directory, then checks and runs that copy, so nothing can swap the file between the check and the run. That closes the gap in the server's own printed command, which checks a file the user can write and then reopens it (`docs/secure-vm.md:46`). Values go in as positional parameters and are never spliced into the string. The script installs itself from that copy (`scripts/cashpilot-vm:1500`).

No secret crosses the boundary, because root makes the key. `--desktop` requires `--yes` and never reads `/dev/tty`, so the prompts at `:1451-1465` are never reached. The script refuses uid 0, a uid that does not exist, and a `SUDO_UID` that differs from `--owner`. The page has already shown the plan: what the VM costs, the packages it installs, and the host changes it makes.

**After the install** the script writes `/usr/local/sbin/cashpilot-vm-desktop`, a root-owned POSIX sh wrapper with mode 0755. It accepts exactly one argument and nothing else. With `start`, `stop` or `remove`, it execs `/usr/local/sbin/cashpilot-vm` with the fixed arguments `start`, `stop` or `remove --yes --json`. Any other argument count or word exits 2. It exits 3 unless `/etc/cashpilot-vm/config` holds `DESKTOP=1`, so it never touches a server-mode install. It sets its own `PATH` and takes no key and no path. It never passes `verify`, so `--prove-red` (`:1714`) cannot be reached through it.

Desktop runs `pkexec /usr/local/sbin/cashpilot-vm-desktop <verb>`. If `pkexec` exits 126, the user dismissed the prompt and the page says "cancelled". If it exits 127 or `pkexec` is missing, there is no agent or no authorization, and the page shows `sudo /usr/local/sbin/cashpilot-vm-desktop <verb>` with a Copy button instead. Desktop reads the result from `status.json` or `remove.json`, so it does not need the terminal's output. The wrapper does not check the caller's uid. Only an admin can pass the default action, and an admin can already run `sudo`.

**Updates.** A new pinned script means Undo, then Install, in version 1. That is cheap because the earners are stateless and their settings stay in Desktop.

### Desktop mode in the script

These changes go to GeiserX/CashPilot in one pull request with tests. Server mode stays byte-for-byte the same, and a golden render test proves it.

1. **Options** (`cmd_install`, `:1377-1393`). Add `--desktop` and `--owner UID`. In Desktop mode, refuse `--ui`, `--port`, `--worker-url` and `--host-worker`, require `--yes`, refuse Unraid, and require `--ref` to be a 40-hex commit. Today the default is `main` (`:1378`). `write_conf` (`:1369-1375`) adds `DESKTOP=1` and `OWNER_UID`. Skip the UI and host-port steps (`:1405-1446`). That covers the UI /16 check (`:1414`), `UI_LOCAL` (`:1418-1421`), `pick_host_port`, the worker URL and the `/api/health` probe.
2. **Key** (`:1458-1465`). Generate it as above and write `worker.key` under `umask 077`, then `chown OWNER_UID` and `chmod 0400`.
3. **Usable KVM.** After `pkg_install` (`:1467`), run `timeout 5 "$q" -machine none,accel=kvm -nodefaults -display none -S -monitor none -serial none`. Exit 124 means KVM works. Any other exit dies with QEMU's message. Preflight only tests that `/dev/kvm` is a character device (`:1083`).
4. **Seed** (`write_seed`, `:1238-1283`). The `.env` drops `CASHPILOT_UI_URL`, `CASHPILOT_WORKER_URL` and `CASHPILOT_SECURE_VM_OF` and carries the generated key. The override sets `- CASHPILOT_UI_URL=` empty. It pins `image:` for both `cashpilot-migrate` and `cashpilot-worker` to one `readonly WORKER_IMAGE="drumsergio/cashpilot-worker:<ver>@sha256:<digest>"`. Today both are a bare `:3.4` tag with `pull_policy: always` (`docker-compose.worker.yml:29-30`, `:127-128`). The override also sets `pull_policy: missing`. `docker-compose.worker.yml` itself does not change, so `COMPOSE_SHA256` (`:57`) and its test (`tests/test_cashpilot_vm.py:62`) stay valid. Desktop mode drops the `/run/cashpilot-vm` and `/run/cashpilot-vm-ask` binds and the tmpfiles entry (`:1251-1283`), because the guard never writes into the guest.
5. **Namespace rules** (`render_ns_rules`, `:271-316`). `cpvm:worker-dnat` gains `-s $VH_IP/32`. `cpvm:ui` is not emitted.
6. **Host chains** (`:474-501`). `HOST_CHAINS` holds `CPVM-POST`, `CPVM-FWD` and `CPVM-IN` only. `CPVM-FWD` drops the DNAT accept (`:482`) and ends with `-o $VETH_HOST -j DROP`. `CPVM-IN` never has the UI accept. `host_rules_ensure` writes the forwarding and `FORWARD` policy changes to the ledger.
7. **The guard fails closed on host rules.** In Desktop mode, a failed `host_rules_ensure` (`:701-706`) runs `link_cut` before it writes failed. Those rules hold the `CPVM-FWD` drop. The guest has no NAT without them anyway.
8. **Every cut is recorded.** The drift-repaired branch (`:676-693`) adds `{at, reason}` to `cuts` (the last 5) and sets `last_cut`. A cut and repair inside one pass is then visible on the page, not hidden behind `ok`.
9. **Network changes** (`egress_ip`, `:245-266`, and a new `net-changed` command).
   - The egress cache stores the path inputs beside the IP: the default route, the host addresses and the connected public subnets, the same inputs the render uses. A cache with other inputs is ignored, whatever its age (today the key is age only, `:255`).
   - A new unit, `cashpilot-vm-netwatch.service` (`Restart=always`), runs `ip -4 monitor route address | while read -r _; do cashpilot-vm net-changed; done`.
   - `net-changed` compares the live path inputs with the ones the fence was rendered from. If they differ, it runs `link_cut` at once, without the guard lock (taking the tap down is safe at any time). It also writes `$RUN_DIR/path-changed`, writes `status.json`, then starts the guard with `systemctl start --no-block`.
   - `guard_pass` treats that flag as a rewrite. It renders with a fresh lookup and clears the flag only after it has rendered with the current inputs. Right before any `link_connect`, it checks that the flag is gone.
   - Our own `net_up` only replaces the same addresses, and `net-changed` leaves out `NET_BASE` addresses as `host_addrs` does (`:225-228`), so the monitor cannot feed itself.
10. **Public status.** A new `write_status` writes `/run/cashpilot-vm-status/status.json`. It creates the directory with an explicit mode 0755, writes a tmp file, sets it to 0644, then moves it into place. `umask 077` (`:31`) makes `/run/cashpilot-vm` untraversable, so the file cannot live there. It is called at the end of every guard pass on every path, including `guard_fail` (`:607-610`), and by `net-up`, `start`, `stop`, `net-changed`, and before and after each self-test. `push_state_to_guest` (`:582-592`, called at `:708`) is not called in Desktop mode.
11. **Self-test in Desktop mode** (`:1566-1672`).
    - With no allowed hole, `probe_targets` excludes nothing (`:1566-1568`).
    - During the run, `run_controls` starts a canary with `systemd-socket-activate -l <addr>:<free port> --accept /bin/true` on each host address and on `VH_IP`. It ships with systemd, which preflight already requires (`:1087-1089`), and `pkg_plan` checks that it exists. The `host` and `host-veth` targets use the canary port, so their control is live on the exact tuple. A `skip` on them is a FAIL.
    - The UI probe (`:1641`) is replaced by a root `curl` with the key to `http://VN_IP:8081/api/status`. It must answer 200 with a `client_id`.
    - `guest_layers` (`:1658-1672`) reports FAIL when the worker lists at least one managed container and `table ip cashpilot` is missing. Today that is a note (`:1666`).
    - The whole run is capped at 90 s with `timeout`. A run that hits the cap is not proven.
    - The result goes into `status.json` with the `golden_sha` it probed, the sha256 of `$STATE/fence.golden`.
12. **When the guard self-tests.** After a successful pass, the guard runs `selftest_once` in two cases. The first is when the last result probed another `golden_sha`, so after every rewrite. The second is when the last run is older than 6 h. It writes `selftest_running` first. If a forbidden target answers, that is a leak: the guard cuts, writes the FAIL lines and touches `$STATE/leak`. `guard_pass` will not connect while the marker exists. `start` clears the marker and the stored result, so the next pass re-proves at once. A function failure, such as the internet being down, is reported but is not a leak. `selftest_if_asked` and its 5-minute throttle (`:1690-1708`) do nothing in Desktop mode.
13. **Red proof, CI only** (`cmd_verify --prove-red`, `:1709-1785`). It passes only when every target whose control is live answers the guest, either reached or refused. Today one answer is enough (`:1743`). This applies to both modes.
14. **Install gate** (`:1516`). Replace the wait for `/data/.worker_key` with `wait_for 300` on the authenticated root `curl` to `http://$VN_IP:8081/api/status`. Then run one guard pass, which self-tests because the golden is new, and write `phase=ready`. The closing `cmd_verify` (`:1524`) is skipped.
15. **`install.json` and the ledger.**
    - The file is `/var/lib/cashpilot-vm-desktop/install.json`: the directory is root 0755 and the file 0644.
    - `phase=installing` is written right after preflight, before `pkg_install` (`:1467`), with `install_pid` and `boot_id`. Each step updates `step`, and the end writes `phase=ready`.
    - The ledger records what the install actually changed: the packages it installed (`PKGS`, `:1018-1035`), `kernel-modules-extra` (`:1058-1074`), whether `ip_forward` was already 1, whether it set the `FORWARD` policy, whether firewalld's trusted zone was added (`:531-537`), and whether `ensure_user` created the user (`:1339-1347`).
16. **Start and Stop.** `start` and `stop` (`:1945-1946`) call `write_status`. In Desktop mode `stop` also runs `systemctl disable --now cashpilot-vm.service` and `start` enables it again, so a stopped VM stays stopped after a reboot.
17. **`remove --json`** (`:1844-1925`).
    - Desktop mode writes `phase=removing` first and skips the `worker_retire` block (`:1866-1885`), which needs a UI (`app/worker_retire.py:19-23`).
    - It prints `{removed, kept, left}` to stdout and to `/run/cashpilot-vm-status/remove.json`, which is kept on purpose and is gone after a reboot.
    - `kept` comes only from the ledger. Forwarding and the `FORWARD` policy appear only if the install changed them, each with the command to undo it by hand. Remove does not undo them itself, because Docker or a VPN set up later may rely on forwarding. Leaving the policy at DROP is the safe state.
    - Remove deletes the wrapper, the netwatch unit, `worker.key` and `/var/lib/cashpilot-vm-desktop`. `install.json` goes only once the disk is gone, as `CONF_DIR` does today (`:1906-1911`). `leftovers` (`:1814-1842`) checks all of them.

### Status on the page

**What root writes and Desktop reads.**

- **`install.json`** (see item 15 above): `schema`, `install_id` (random), `owner_uid`, `phase`, `step`, `install_pid`, `boot_id`, `script_sha`, `worker_url`, `net_base`, `ram_mb`, `cpus`, `disk_gb`, `ledger`.
- **`status.json`**: `schema`, `install_id`, `boot_id` (from `/proc/sys/kernel/random/boot_id`), `checked_at`, and the guard's result `{state: ok|failed, reason}`. Also `tap: up|down` as observed after the pass, and `guest: running|stopped` from `guest_pid` (`:814-819`). Also `host_rules: ok|failed`, `golden_sha`, `path {gateway, dev, addrs[]}`, `cuts[]`, `last_cut`, `selftest_running`, and `selftest {checked_at, golden_sha, ok, leak, lines[]}`.

**How Desktop reads it.** Desktop caches nothing but its own live call to the worker, for at most 10 s. `internal/linuxvm/status.go` is one pure function from these readings to `securevm.Status`.

| Reading | Page |
|---|---|
| not x86_64, no `/dev/kvm` character device, or no `/run/systemd/system` | Available false, with the reason |
| `/etc/systemd/system/cashpilot-vm.service` exists (it is world-readable) but no `install.json` | Available false: "A Secure VM set up by the CashPilot server's script is installed here. Desktop leaves it alone." |
| `install.json` with another `owner_uid` | Available false: "A Secure VM for another user of this computer is installed here." |
| no `install.json`, no units | Installed false |
| `phase=installing` and `install_pid` alive in this boot | Busy install, with `step` |
| `phase=installing` and the process gone, or `phase=removing` | Unfinished or Leftovers, with Undo |
| `script_sha` differs from the pin | UpdateNeeded: "Undo, then Install. Your earners' settings stay." |
| status missing, unparsable, unknown `schema`, older than 150 s, from another boot or another install | Fence unknown, Network unknown, with the reason |
| fresh, guard ok, tap up, path matches, and `selftest.ok` with `selftest.golden_sha == golden_sha` | Fence held |
| fresh, guard ok, tap up, path matches, no green self-test of the current golden | Fence unproven: "checking the new fence" |
| fresh, `selftest.leak` | Fence reprove-needed, with the FAIL lines |
| fresh, tap down with a reason from the guard or `net-changed` | Fence cut, with the reason |
| fresh, guard failed and tap still up | Fence unknown: "the guard could not cut the guest. Run `sudo cashpilot-vm stop`." |
| Desktop's own default route or IPv4 address set differs from `status.json`'s `path` | Fence unknown: "the network changed, the guard is checking" |

**Network** is connected only when the status is fresh, the guest is running, the tap is up and `host_rules` is ok. Desktop's own authenticated `GET /api/status` to the worker must also have succeeded within the last 10 s. It is off when the guest is stopped. Otherwise it is disconnected or unknown, with the reason.

**Changes** lists `cuts[]`, for example "cut at 14:02, drift repaired after an exact check". The page shows "checked N s ago".

Desktop reads `/proc/net/route` and the interface addresses to compare its own view of the network with `path`. It is a second layer behind `net-changed` and does not depend on the netwatch unit running.

**Why 150 s.** The timer runs every 60 s with `AccuracySec=5` (`:888-897`). A self-test is capped at 90 s and writes `status.json` before and after. The server's 600 s allowance (`app/layers_ui.py:232`) was sized for a 5-minute push into the guest, and it is not used here.

**Cases that must not read held.**

- **QEMU crashes after the last write.** Network goes disconnected on the next read, because Desktop's live call fails. The fence is the namespace, which still drops with no guest, so Fence stays as proven. The next pass writes `guest: stopped`, and systemd restarts the guest (`Restart=on-failure`, `:872`).
- **A firewall change inside the namespace.** Only root can make one. The guard cuts within 60 s, then repairs it and records the cut (`:676-693`). If the guard itself dies, held drops at 150 s. This leaves a window of up to 60 s for a change that root software makes between passes. It is listed under Limits.
- **The guest's own fence field** (`app/worker_api.py:585`) is never read.
- **A failed host-rule repair** now cuts the tap, and the page says cut, with the reason.
- **A cut and repair inside one pass** shows in Changes.
- **After a reboot** `status.json` is missing until the first pass of `net-up`, so the page reads unknown.
- **After suspend and resume** the status is stale until the next pass, and `net-changed` fires on the route change that resume causes.

### Verify

There is no request channel from the user to root in version 1. The guard proves the fence on its own after every rewrite and every 6 h, and held already requires a proof of the rules in force now.

Verify reads `status.json` and makes Desktop's own authenticated call to the worker. If a probe of the current golden is pending or running, it waits up to 120 s for it. Each result is tied to the `golden_sha` it probed, so Verify can never show a run against other rules.

The possible outcomes are green, red with the FAIL lines, "not finished in 120 s, the guard may be busy", and "the VM is stopped". The proof steps come from `selftest.lines`. The green steps are host, host-veth, lan-gateway, lan-device, tailnet, metadata and home-public-ip. The check steps are internet, gVisor, the guest's LAN fence, and "Desktop reaches the worker". `ProvedAt` is `selftest.checked_at`.

The red proof opens the fence on purpose, and the script itself says to run it only on a throwaway host (`:1728`). It runs in CI on every change to this code, per target. The page shows the red step as `n/a`, with "runs in CI on every change to the fence". This is a real difference from macOS, where the red proof runs at install.

### Placing an earner

**Which earners may go in.** `internal/linuxvm/allow.go` holds exactly `earnfm`, `iproyal`, `packetstream`, `proxybase`, `proxylite`, `proxyrack`, `repocket` and `traffmonetizer`.

- Each has `volumes: []` (for example `services/bandwidth/repocket.yml:42`), no devices, serial devices or GPU, an active status, and a `mem_limit` of 256m or less.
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

**Into the VM** (`Place(slug, "vm")`). Placement is VM-first only, with no question asked and no form shown.

1. Desktop takes `secureVMPlaceMu` (`app.go:85-88`) and the slug's deploy lock (`app.go:1639-1660`).
2. It refuses in each of these cases, with the reason in the row:
   - The earner runs here now (`deployedHere`, `worker_api.go:752-758`): "Runs on this computer now. Remove it here first." On Linux, `SecureVMPlace` returns this before the `StopService` at `app_securevm.go:131`, so nothing on the host is ever stopped.
   - Its settings are not saved: "Save its settings on its page first."
   - The VM is not running, or Fence is not held.
3. `GET /api/status` gives the worker's `client_id` and arch. `DeployState(slug)` (`internal/workerapi/client.go:167-193`) must say `NoContainer`. If another container is there, Desktop refuses and names it. It never replaces a container it did not record, and the lead path's approval logic (`lead_workers.go:333-345`) is not used.
4. Desktop builds the spec with `workerapi.BuildDeploySpec` (`client_spec.go:58`) from the stored settings, with `DeviceName(prefix, client_id, 0)`.
5. In one SQLite statement, Desktop inserts `securevm_placements(slug, state=deploying, install_id, sent_at)` only if no deployment row exists for the slug. It then reads the deployment table once more. If a row appeared, it deletes the record and refuses.
6. Desktop sends `DeployChecked` (`client.go:236`) with `expected_container: "none"` and never `replace_existing`. The worker refuses a replacement under its own deploy lock (`app/worker_api.py:3184-3194`).
7. On success the record becomes `placed` with the container id. On a definite refusal the record is deleted. A reply that may have been lost (`workerapi.Error{Unknown: true}`, `client.go:296-341`) leaves the record at `deploying` and returns `securevm.MayStillRun`.

**Out of the VM** (`Place(slug, "host")`) removes the earner from the VM. It does not start it here.

1. The record becomes `removing`.
2. Desktop sends `DELETE /api/containers/{slug}` and reads the reply in full. A `proxied_error` inside a 200 counts as a failure.
3. A 404 does not end the removal, because the worker returns 404 for any `ValueError` (`app/worker_api.py:3486-3487`). The record is deleted only when `DeployState(slug)` says absent and no deploy of this slug was sent in the last `DEPLOY_DEADLINE_SECONDS` (3600, `app/constants.py:92`). A deploy request may still finish that long after the worker took it (`app/worker_api.py:3126-3128`), so a late deploy cannot come back after the record is gone.
4. The page shows the earner as running nowhere, with a link to deploy it here from its page.

**Reconcile.** On each live listing, Desktop updates the records:

- A `deploying` record whose slug the guest shows running becomes `placed`.
- A `deploying` record that the guest has not shown for longer than the deadline offers "Try again" or "Forget". Nothing is released by a timer alone.
- An allowlisted `cashpilot-<slug>` container in the guest with no record gets a `placed` record, so the host gate closes and stays closed.

**The one-location gate.** `internal/services` gets `refusePlaced(slug)`, which returns `ErrInSecureVM` ("runs in this computer's Secure VM") when a placement record exists in any state. An unreadable record refuses too.

- It is called first inside `refuseHeld` (`internal/services/restore.go:94`). Every host deploy and start path already goes through that function:
  - `DeployWallet` (`manager.go:435`), which `Deploy`, `DeployImage` and `DeployWith` funnel into, as do the Deploy button, wallet and admin-step deploys, image-update redeploys and a joined server's deploy (`app.go:1681`, `worker_api.go:731`).
  - `DeployRouted` (`routes.go:220`).
  - `startAllowed` (`routes.go:106`), which covers `Start`, `Restart`, `StartCopy` (`instances.go:138`), `RestartStuckCopy` (`auto_restart.go:181`) and `StartFailedStarts` (`failed_starts.go:40-48`, run from `app.go:399`).
  - `Restore` (`restore.go:76`).
- It is also called alone at the top of `DeployProxied` (`proxies.go:378`) and `StartProxied` (`proxies.go:563`), which `Start` reaches before any gate (`manager.go:657-659`). Restore behaviour on those two paths does not change.
- Across the window and the `--daemon` helper (`daemon.go:25-44`), which share one SQLite file, `deployService` reads the placement record again after `DeployWallet` returns. If a record appeared during the deploy, it removes the host copy it just made and returns `ErrInSecureVM`. Place checks deployments after writing its record, and the host deploy checks records after writing its deployment, so at least one side always sees the other. The worst case is a few seconds of two copies while a user's Place and a joined server's deploy of the same earner land in the same second.

### Undo

Undo deletes the VM's earners. It does not bring them back here.

1. The dialog lists the earners in the VM: "These stop and are deleted with the VM. Their saved settings stay, and you can deploy them on this computer later." It also lists the ledger's kept items.
2. Every record becomes `removing`, so host deploys stay refused until the VM is gone.
3. `pkexec` runs the wrapper's `remove`, or the user runs the printed `sudo` line. The page shows `{removed, kept, left}`.
4. When `install.json` is gone, the disk is gone, and Desktop clears every record. It also clears them when `install.json` carries another `install_id`, because the VM that held the earners no longer exists. If the disk is in `left`, the records stay and the page shows Leftovers with Undo again. The script keeps `CONF.removing` as its own marker (`:1903`).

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
   - `client.go`: the proxy-less client bound to `VH_IP`, with 3 s dial timeouts and the key read fresh on each call.
   - `root.go`: the install command, the `pkexec` call and the `sudo` text.
   - `allow.go`: the allowlist.
   - `engine.go`: Install shows `AdminCommand` and polls `install.json`, OpenScreen returns "not on Linux", and Start and Stop go through the wrapper.
4. `app_securevm.go`:
   - `secureVMApps` (`:35-60`) lists the allowlist on Linux.
   - `SecureVMPlace` (`:118-151`) refuses `here && vm` on Linux and never calls `StartService` after `host`.
5. `internal/store` gets the table `securevm_placements(slug PRIMARY KEY, state, install_id, sent_at, container_id, updated_at)`, migrated like the other tables. `internal/services` gets `refusePlaced` as above.
6. `frontend/src/render/securevm.ts`:
   - With `noScreen`, it hides the screen button (`:186`), Sign in (`:222-224`) and the signed-in part of the state line (`:220`).
   - The install block (`:266-269`) shows `AdminCommand` with Copy.
   - The macOS licence line and the words that name pf, softnet, Bonjour and Tart get Linux forms, chosen by `Platform`, in every locale under `frontend/src/locales/` and in the `go.securevm.*` keys.
7. These stay untouched: `fleet_server.go`, `lead_workers.go` (`leadOnlyError` at `:96-104`, whose hub-off return is at `:101`), `workerFor`, `SetFleetDeviceIssuedKey` (`internal/store/fleet_commands.go:42`), `SweepStaleFleetDevices` (`internal/store/store.go:1055`) and the heartbeat decoder (`fleet_server.go:65-87`). The guest sends no heartbeat. Its earners' state comes from the live `GET /api/containers`, and any error reads unknown, never no.

## Limits

- **x86_64, a usable `/dev/kvm` and systemd only.** The script refuses aarch64 and non-systemd hosts (`:1082-1089`). Unraid, Flatpak and Snap builds are not offered. One Secure VM per computer and one owner uid. It cannot coexist with a server-mode install.
- **Placement is VM-first only.** There are no moves of earners that run here and no return on Undo. Eight stateless bandwidth earners are allowed. No earner that keeps data, no GPU, USB or miner earner, no desktop-only app, no screen and no Sign in.
- **No red proof on the user's computer.** It runs in CI on every change, and the page says so.
- **No on-demand self-test.** Proofs run on every rule change and every 6 h.
- **An admin password on every Start, Stop and Undo,** because the default `pkexec` action does not remember it. Minimal desktops with no polkit agent get a printed `sudo` line instead.
- **The first install is a copied command, not one click,** on the tarball and on the AUR package alike.
- **A fixed size.** 2048 MB RAM, 2 CPUs and a 20 GB disk that grows as used (`:1378`). Updates are Undo, then Install.
- **Gaps that remain.** The page shows each of them:
  - A namespace change made by root software between guard passes can read held for up to 60 s. The guard then cuts. Only root can change the namespace.
  - After a network change, the guest can briefly reach the new network's public IP (hairpin) or a public-numbered neighbour subnet. This lasts from the kernel's route change until `net-changed` cuts it, about 1 s. Private, CGNAT and link-local ranges are always dropped. The fresh egress lookup takes up to 15 s with the guest cut. The page reads cut or unknown in that time, never held.
  - If netwatch is not running, the guard's next pass, within 60 s, plays the same role.
  - The home's public IP can change without any route change. Then the old cache is used for up to 120 s, as in server mode.
  - Docker re-inserts its own `FORWARD` jumps ahead of ours when its daemon restarts. Until the guard puts ours first again, within 60 s, a host container can open a connection to `VN_IP:8081`. The bearer still stops it with 401.
- **Two copies can run for a few seconds.** That happens if a joined server deploys an earner to the helper at the same moment the user places it from the window. The two-sided check removes the host copy.
- **The worker without a UI is a less-used path.** Each allowlisted earner still needs one real run under `runsc-hostnet` in the guest. The eight providers' terms must be read for VM clauses before release, and any refusal goes into the catalog as `guest.refused`. `iproyal` and `traffmonetizer` carry `proxy_prohibited` (`iproyal.yml:92`, `traffmonetizer.yml:65`). A VM on the same home line is not a proxy, but this must be confirmed. No signup URL changes, so the referral codes stay as they are.
- **Packet counts are not shown.** `Status.Blocked` stays unknown.
- **The CI substrate.** GitHub's hosted `ubuntu-latest` with `/dev/kvm` is the only CI substrate. If it goes away, the jobs move to a self-hosted x86_64 runner, never to Apple silicon. Apple silicon has no x86 hardware virtualization, so an amd64 guest under KVM cannot run there.

## How we test it

Each test names the change that turns it red.

**CashPilot unit tests** (pytest, sourcing the script with stubs as `tests/test_cashpilot_vm.py:40-56` does):

- **The Desktop render.** It has no `cpvm:ui`, the exact `worker-dnat` line with `-s VH_IP/32`, no `CPVM-PRE` or `CPVM-OUT`, and the final `CPVM-FWD` DROP. A golden file keeps the server render byte-equal to today's. Run against today's code, it fails on all three Desktop-mode lines.
- **The override.** Both worker services name the same `WORKER_IMAGE` with `@sha256:`, and `CASHPILOT_UI_URL=` is empty. Deleting the empty line, or putting a bare tag back, fails it.
- **The status file under `umask 077`.** The directory is 0755 and the file 0644. Today's `RUN_DIR` path fails it.
- **The egress cache and `net-changed`.** A changed stub of `ip route` or `ip addr` forces a lookup and calls `link_cut`. The same inputs use the cache, which is the control.
- **An install without a tty.** `install --desktop` under `setsid` with stdin from `/dev/null` and the heavy steps stubbed never reads `/dev/tty`, and `worker.key` is 0400 and owned by the owner. Today it dies on the key prompt.
- **The wrapper.** `start`, `stop` and `remove` run the stub with exactly `start`, `stop` and `remove --yes --json`, which is the control. `verify --prove-red`, `remove extra`, an empty argv and `install` exit 2. A config without `DESKTOP=1` exits 3. Deleting the argument-count line lets `remove extra` through.
- **The ledger.** With `ip_forward_was=1`, `kept` never mentions forwarding. With an empty package list, it names no package.
- **Self-test rules.** A host target without a live canary makes the verdict red. One live target that stays blocked in the red run makes `--prove-red` fail, which today's any-one rule (`:1743`) does not. One earner without `table ip cashpilot` is a FAIL. With zero earners it is a note.
- **The guard.** With `$STATE/leak` present, the pass leaves the tap down. A failed `host_rules_ensure` in Desktop mode calls `link_cut`.

**CashPilot KVM end to end** (a new workflow on `ubuntu-latest` with `/dev/kvm`, on PRs that touch `scripts/cashpilot-vm` and nightly). Each negative step has a positive control on the same path.

1. `install --desktop --owner <test uid>`.
2. As that user, the key gets 200 from `VN_IP:8081/api/status` and no key gets 401. Inside the guest, `printenv CASHPILOT_UI_URL` is empty and the worker logged "No CASHPILOT_UI_URL".
3. A container on the host's Docker bridge times out on `VN_IP:8081`. The control is the same container reaching `https://deb.debian.org`.
4. A second namespace acting as a LAN peer, with a route to `10.213.0.0/16` through the host, times out on `VN_IP:8081`. The control is the same namespace reaching a host service on its own veth address.
5. `status.json` shows guard ok with `selftest.golden_sha == golden_sha`.
6. `--prove-red`: every live target answers, then the next run is green again.
7. `ip netns exec cashpilot-vm iptables -I FORWARD 1 -j ACCEPT`: within 70 s the tap was seen down, `cuts` grew and the journal says DRIFT. Then it recovers.
8. A dummy link with a public /24: `net-changed` cuts within 2 s, then a rewrite and a fresh self-test of the new golden follow.
9. A lab earner with no volume is deployed, and `table ip cashpilot` is deleted in the guest. The next `verify --json` is red.
10. `remove --json`: `leftovers` is empty and `kept` matches the runner's forwarding before the install.

One variant of the job runs with a deliberately broken render (the `-s` and the `FWD` DROP removed). It must fail step 4, which proves the job can go red.

**Desktop unit tests** (every PR):

- **`TestStatusNeverHeld`.** One all-good reading must map to held. That is the positive control: a mapping that always says unknown fails it. A generated loop flips one field at a time to its failing value. The fields are: stale, another boot, another install, another owner, guard failed, tap down, host rules failed, no proof, a proof of an older golden, a leak, a path mismatch, an unknown schema. None may read held. Cut appears only with tap down and fresh. Because each negative row changes one field, deleting any check turns its row red.
- **`TestPlacedRefusesEveryHostPath`.** Reflection finds every exported `Manager` method whose name starts with `Deploy`, `Start` or `Restart`. Each is called with a placed slug and must return `ErrInSecureVM`. The control: the same calls do not return it once the record is gone. A new deploy method without the gate fails the test.
- **Placement.** An Unknown error leaves `deploying` and returns `MayStillRun`. A 404 while `DeployState` still shows a container keeps the record. An absent container within 3600 s of a send keeps it. `deployedHere` refuses Place. The two-sided check removes the host copy when a record appears during a deploy. Reconcile adds a record for an unrecorded guest container.
- **`TestAllowlistIsStateless`.** It runs over the embedded catalog. Its own negative case adds `urnetwork` and `xmrig` and must fail.
- **`TestClientIgnoresEnvProxy`.** With `HTTP_PROXY` pointing at a recording server, a VM call never reaches it. The default `workerapi` client fails this test.
- **`TestClientNeedsVeth`.** Without `VH_IP` on the host, the dial fails before any byte is sent.
- **`TestKeyNeverInArgv`.** Every root call's argv is `[pkexec, wrapper, verb]` only, and the key and its path never appear.
- **`TestEmbeddedScriptMatchesPin`.** One flipped byte fails it. `GOOS=linux go vet ./...` fails on the old build tag, because `newSecureVMEngine` would be defined twice.

**Desktop lab CI** (a new job, `linuxvm-lab`, on `ubuntu-latest` with `/dev/kvm` and `-tags linuxvmlab`, on PRs that touch `internal/linuxvm`, placement or the pin):

1. A Go test builds the exact install command the page prints and runs it with `sudo -n`.
2. `engine.Status` reaches Installed with Fence held.
3. Place `repocket` with dummy settings. The guest shows the container.
4. A host `Deploy` of `repocket` gets `ErrInSecureVM`.
5. Place `host`. `DeployState` says absent and the record is gone.
6. Break the fence in the namespace. Status must leave held within 150 s. This step proves the job can fail.
7. Undo. `Left` is empty and the records are cleared.

The job needs no GUI and no listener. It drives the engine directly.

## The order of the work

1. GeiserX/CashPilot: the Desktop mode of `scripts/cashpilot-vm` with its unit tests. Server mode stays the same. The fix to the red rule applies to both modes.
2. GeiserX/CashPilot: the KVM end-to-end workflow, with its broken-render variant.
3. This repository: this note.
4. This repository: `internal/linuxvm` without placement, `securevm_linux.go` and the build tag, `NetUnknown`, `NoScreen` and `AdminCommand`, and the Linux page and strings in every locale. Tests: status, client, argv and pin.
5. This repository: the placement table, `refusePlaced` and its calls, the allowlist, Place and Undo, with their tests.
6. This repository: the `linuxvm-lab` CI job.

Each step is one pull request. Nothing is released until the owner says so.

## Open questions

- Version 2 could move earners that already run here into the VM, and bring them back on Undo, on the same placement record. Is that worth the move lock it needs?
- A custom polkit action with `auth_admin_keep` would cut the password prompts for Start and Stop, at the cost of one policy file to write and remove. Should we wait for user feedback?
- Should Verify be able to ask for a fresh self-test? That needs a request channel from the user to root, which version 1 avoids.
- Once the AUR package ships with a root-owned binary, should Desktop offer `pkexec` for the first install too?
- A bigger guest at install would let the three RandomX miners in. Should the page offer a size choice?
