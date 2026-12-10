# Proxied copies

A proxied copy is an extra copy of a service that leaves through a proxy
instead of this computer's own internet connection. Providers count devices per
public IP, so one computer can earn on several IPs: its own, plus one per proxy.

You add a proxy once under **Fleet**, **Proxies**, then pick **Run a copy
through this proxy** and a service already deployed here. The copy runs with
the same settings as that service, under its own device name (`-p3` is added
for proxy 3). Copies run on this computer only.

This is the same feature as the CashPilotClub web app's
([proxied copies](https://geiserx.github.io/CashPilot/proxies/)), with the
differences listed in [Where Desktop differs](#where-desktop-differs).

A service can also run only through a proxy, from its first start: see
[Route a service at deploy](#route-a-service-at-deploy).

## Route a service at deploy

A proxied copy runs beside the service, so the service itself still starts once
from this computer's own IP. If the provider must never see that IP, pick a
**Route** on the service's setup card. The choices are this computer's own IP
(the default) and each of your proxies. With a proxy, the service runs only inside
its tunnel, from its first start.

- Only services that can run through a proxy get the choice, by the rules in
  [What cannot run through a proxy](#what-cannot-run-through-a-proxy). The
  card says why when a service cannot. Custom services are deployed first and
  then get a copy through the proxy.
- It runs with the settings you deploy it with, under the device name you give
  it. No second device is registered.
- It runs once, in a tunnel of its own. To route a service that already runs
  from this computer's own IP, remove it first, then deploy it with the route.
- Stop, Start, Restart, Logs and Remove act on it. It is listed on the Proxies
  page with the proxy it runs through.
- The app remembers every service routed here, also after you remove it. A
  later deploy from this computer's own IP asks you first, removes the routed
  copy, and then runs the service directly.

Routing hides this computer's IP from the service's own traffic. It does not
hide it from the provider's website, your earnings login or a referral page
you open in the browser: those come from wherever they run.

Start the app with `CASHPILOT_PROXIED_ONLY=true` in its environment and it
refuses every service that does not run through a proxy: a deploy, and a Start
or Restart of a service that runs from this computer's own IP. A service that
was already running that way is stopped when the app starts and checked again
every 30 seconds; Docker would otherwise start it after each reboot. Until the
app is up after a reboot it can run for a moment, so remove such services (or
deploy them again with a route) rather than leave them stopped. The app itself
cannot change this setting.

## What a proxy can be

| Type | What you give it | Notes |
|---|---|---|
| SOCKS5 | host, port, optional user and password | TCP only: the tunnel lets out only TCP to the proxy's port, so SOCKS5 UDP ASSOCIATE relays are dropped. Name lookups still work (see [DNS](#dns)). |
| HTTP CONNECT | host, port, optional user and password | TCP only. Name lookups still work (see [DNS](#dns)). |
| Tailscale exit node | an auth key, the exit node's name or 100.x address, and optionally a login server (for headscale) | Traffic leaves from the exit node's connection. See [Tailscale exit nodes](#tailscale-exit-nodes). |

Any provider works. Nothing in CashPilotClub is specific to one.

SOCKS5 and HTTP CONNECT send the proxy user and password in the clear, so
anyone on the path between this computer and the proxy can read them and use
your proxy account. Use a proxy reached over a network you trust, or a
Tailscale exit node, whose traffic is encrypted end to end.

The definition, login and auth key are stored encrypted. The window only
learns whether a secret is set: an edit form leaves those boxes empty, and
leaving one empty keeps what is stored. To drop a stored user or password, tick
the matching **Remove the stored** box and save.

A stored secret is kept only while the proxy points at the same server. When
you change a SOCKS5 or HTTP proxy's host or port, or a Tailscale proxy's login
server, type the user, password or auth key again (or tick **Remove the stored**
to save without it); the save is refused otherwise. So an edit can never send a
stored credential to a server it was not entered for. A new name, cap or exit
node keeps the stored secret.

**Test** starts a throwaway tunnel, reports the exit IP and country it gets,
and removes it. A failed test stays on the proxy, with the reason, until the
next test.

Use the proxy user and password your provider gives, not your dashboard login.
Many residential providers rotate the exit IP on every connection unless you
ask for a sticky session, usually inside the user name (for example
`user-session-abc123`). If you leave rotation on, tick **Rotating exit IP**,
because the exit IP shown is sampled once when the tunnel starts.

### Add many at once

**Paste a list** in the Proxies section takes the list your proxy seller gives
you, or the `proxies.txt` of another tool, one proxy per line. You can also
pick a text file; it is read into the box and never sent anywhere.

| Shape | Example |
|---|---|
| URL | `socks5://user:password@gate.example.net:7000`, `http://203.0.113.20:8080` |
| user and password first | `user:password@gate.example.net:7000` |
| host and port only | `gate.example.net:7000` |
| host, port, user, password | `gate.example.net:7000:user:password` |
| user, password, host, port | `user:password:gate.example.net:7000` |
| separated by commas or tabs | `gate.example.net,7000,user,password` |

`socks5h://` and `socks://` are read as SOCKS5, since the tunnel always
resolves names through the proxy. A line with no scheme takes the type you
pick for the list. Lines that start with `#` are skipped. `https://` and
`socks4://` proxies, and IPv6 addresses, are refused: the tunnel speaks
SOCKS5 and HTTP CONNECT over IPv4. A Tailscale exit node is added one at a
time with **Add proxy**. One paste holds at most 500 proxies and 100,000
characters.

A password may hold `:`, `@`, `/`, `'`, `"`, `$`, a comma or a space. In a
URL, write the user and password percent-encoded, as URLs need. The other
shapes have limits:

- `host:port:user:password`: the password is the last field and keeps every
  character, `:` too.
- `user:password@host:port`: the user name ends at the first `:` and the
  password runs to the last `@`, so the password may hold `:` and `@`. The
  user name cannot hold `:`.
- `user:password:host:port`: exactly four fields, so the password cannot
  hold `:`.
- Separated by commas or tabs: the line splits at its first three
  separators, so the password keeps any after them, but spaces at its start
  and end are dropped.

The table shows only that a line has a password, never the password, so it
cannot show where one was cut. For a password with spaces at either end, or
with `:` in the `user:password:host:port` shape, use a URL with the password
percent-encoded. In the four-field shapes the host must be an IPv4 address or
a name with a dot; for a host like `localhost`, use `user:password@host:port`
or a URL. A line that still fits two shapes, such as
`user.name:1234:gate.example.net:8080` or
`alice.example:1080:session@gate.example.net:7000`, is refused rather than
guessed: write it as a URL.

**Check the list** reads every line and adds nothing. The table shows the
type, host and port of each line, whether it has a user and a password (never
their values), and why a line is refused. A refused line shows only its
number, its type and why: what was read as its host could be a user name or a
password. A line with the same host, port,
user and password as an earlier line, or as a proxy you already added, is
marked as such and skipped. Another user or another password on the same
server is another proxy: sellers put a sticky session or a country in either.
**Add** then adds every ready line in one step, with the cap, stop
percentage, reset day and **Rotating exit IP** you set for the list. If
adding fails part way, none are added. A change to the list or its settings
after the check clears the table, and **Add** sends the list and settings that
were checked, so it only adds a list you checked, and adds it once.

Each proxy is named after the **Name** you give, with a number, or after its
host and port, cut so that the number always fits in 80 characters. A number
a proxy you already have uses is skipped. A name never
holds the user, since a seller's user name can carry your account or session
id. Users and passwords are stored encrypted, as for a proxy added by hand.

Nothing is tested or started by the import. Test each proxy from its card
before you run copies through it.

## How it works

Each copy is two containers:

1. A **tunnel** from `drumsergio/cashpilot-tunnel`, pinned by digest
   (`CASHPILOT_TUNNEL_IMAGE` can point at a mirror, with an exact tag or digest
   only). It owns a network namespace and makes the proxy the only way out.
2. The **earner**, started in the tunnel's network namespace. It has no network
   interface of its own.

The tunnel loads its firewall first: every outgoing packet is dropped unless it
goes into the tunnel or is the tunnel's own connection to the proxy (for
Tailscale, a packet tailscaled marked as its own). Then it starts
[tun2proxy](https://github.com/tun2proxy/tun2proxy) for SOCKS5 and HTTP, or
tailscaled for Tailscale, and probes an exit through the tunnel. The earner
starts only after the probe sees an exit IP within 45 seconds, and, when the
app knows this computer's public IP, one that is not this computer's. Otherwise
the copy is refused and the tunnel removed.

### It fails closed

If the proxy goes down, the tunnel process dies or the tunnel container stops,
the earner cannot send a packet anywhere: not to the internet from your own IP,
not to your LAN. It stops earning; it never leaks. The web repository's
`scripts/proxy_leak_test.sh` and `scripts/proxy_leak_test_tailscale.sh` prove
this for the tunnel image against a real Docker daemon.

A tunnel has no restart policy: Docker never starts one by itself. After a
reboot, a runtime restart or a crash, the app starts a tunnel that is down
within a minute, unless you, the cap or the [tunnel watchdog](#the-tunnel-watchdog)
stopped it. It starts the earner only once the tunnel has written its ready
file, which happens after the firewall is in and an exit was seen. A tunnel
made before isolated copies keeps its old restart policy, so Docker still
restarts that one, until its copy is deployed again.

### Hardening

The tunnel gets `NET_ADMIN` and `/dev/net/tun` and nothing else: every other
capability dropped, never privileged, `no-new-privileges`, a read-only root
filesystem, a process limit, no Docker socket and no published ports. Its log
is capped at two files of 1 MB, and tun2proxy logs at `warn`, so it holds errors
and never the sites the earner reaches. The proxy URL or auth key reaches the
tunnel as files, never as a label or an environment variable.

The earner keeps the hardening every deploy gets. An earner in the tunnel's
namespace never holds `NET_ADMIN` or `NET_RAW`, since there they would let it
change or bypass the firewall: a copy that needs one runs in an
[isolated tunnel](#copies-that-need-net_admin-or-net_raw) instead. No proxied
earner ever holds `SYS_ADMIN` or `ALL`, a host device other than
`/dev/net/tun`, or privileged mode.

### Copies that need NET_ADMIN or NET_RAW

An earner with `NET_ADMIN` can rewrite the firewall of its namespace. One with
`NET_RAW` can send raw packets past it. In a shared tunnel, that firewall is
the only thing that keeps traffic in the proxy. So such an earner never joins
a namespace that holds a tunnel's firewall. It gets an **isolated tunnel** of
its own, made of two containers:

- **The tunnel the copy joins** (`cashpilot-tunnel-<service>-p<id>`). It runs
  `cp-inner` and sits only on an internal Docker network with no parent
  interface, `cashpilot-tunnel-gate-<tag>`. That network reaches neither this
  computer, nor your LAN, nor any other container. Its only route is to the
  gate.
- **The gate** (`cashpilot-tunnel-gate-<tag>`). A normal tunnel with the
  proxy's settings, on Docker's bridge (or the fenced network) and on that
  internal network. Its firewall forwards what comes from the copy into the
  tunnel and nowhere else: never to this computer's own connection, never to
  a private or tailnet range. Replies come back only for connections the copy
  opened.

The copy can do what it likes to its own namespace: flush its rules, change
its routes, send raw frames. Every packet still reaches the gate or nothing,
and the gate's firewall is in the gate's namespace, out of the copy's reach.
The gate is made new, from the proxy as stored, every time the tunnel starts,
and is removed with it. If the gate goes down, the app stops the tunnel and
its earner, and starts both again within a minute.

The one other way out is Docker's own resolver at `127.0.0.11`, which the
Docker daemon answers from outside the namespace. Docker engines before 25.0.5
(and before 23.0.11 on the 23 line) send a lookup from an internal network out
through the host when the host's own resolver is a loopback address, such as
a Pi-hole or dnsmasq on `127.0.0.1` (CVE-2024-29018). So the app creates the
tunnel the copy joins with a resolver of its own (`1.1.1.1`). With one set, an
older engine sends the lookup from the copy's namespace, which leads only to
the gate, even after the copy flushed its rules. A fixed engine (25.0.5,
26.0.0 and later, 23.0.11) does not forward a lookup for a container on an
internal network at all.

What you accept when you tick these:

- `NET_ADMIN`: the copy can change the network of its own namespace.
- `NET_RAW`: the copy can send raw packets. They reach only its gate.
- `/dev/net/tun`: the copy gets this computer's tun device, to build tunnels
  inside its own namespace.
- No inbound connections: a service that waits for connections from the
  internet (Mysterium) cannot be reached behind a proxy, so it can earn less
  or nothing.

Each is less contained than a copy without it, even with the gate. A kernel
bug reachable with `NET_ADMIN` or `NET_RAW` is still reachable. The ticks are
stored with the copy (or with the routed service's route). If the catalog
later asks for one more, the copy does not start again until you add it again
and tick it. The copy's row shows a **reduced isolation** badge with the
reasons. **Withdraw** removes the copy, and its volumes stay.

Isolated tunnels need Docker. On Podman, a copy that needs one is refused.

### The tunnel watchdog

Every tunnel and every gate runs `cp-watch` for as long as it runs:

- Every 5 seconds, it compares the tunnel's firewall with the one it loaded.
  A firewall it cannot read counts as a change.
- Every 10 minutes, it sends a probe through the tunnel and checks that the
  probe does not leave from this computer's own IP.

An isolated copy may change the firewall of its own tunnel (`cp-inner`), so
`cp-watch` there runs only the exit check. The firewall check runs in its gate.

When either check fails, it stops the tunnel with exit status 86. The app reads
that status within a minute and records the copy as stopped by the watchdog,
so nothing starts it again: not the start of a tunnel that is down, and not a
cap reset. The copy's row says the watchdog stopped it. It runs again only when
you press **Start**, on a fresh tunnel and a fresh gate.

### LAN isolation

With [LAN isolation](configuration.md#lan-isolation) on, the tunnel joins the
fenced `cashpilot-isolated` network, like every other bridge earner, so a
SOCKS5 or HTTP proxy at a LAN or tailnet address cannot be reached: use one on
the internet. A Tailscale exit node still works by its 100.x address, because
tailscaled reaches it through the node's public endpoints, not that address. With
isolation off the tunnel runs on Docker's default bridge, and its own firewall
is what keeps the earner off your LAN. A tunnel created before v0.39.1 ran on
the default bridge in every mode, and stays there until its copy is deployed
again.

For SOCKS5 and HTTP the tunnel does not filter private destinations inside the
tunnel, so the earner reaches whatever the proxy itself can reach and allows. A
proxy that connects to private addresses on its side gives the earner that
network. Use a proxy that refuses private destinations. Tailscale tunnels drop
private and tailnet ranges inside the tunnel.

## DNS

Name lookups from the earner never leave this computer directly. For SOCKS5
and HTTP, tun2proxy answers them inside the tunnel and passes the name to the
proxy when a connection opens, so the proxy resolves it where it is. This works
with plain HTTP CONNECT proxies, which cannot carry DNS themselves. A Tailscale
tunnel runs no tun2proxy: lookups sent to Docker's resolver are redirected to
1.1.1.1 and travel through the exit node like any other packet.

## What cannot run through a proxy

A service is refused, with the reason, when its catalog entry needs:

- host networking, or another container's network;
- published ports;
- host directories (a named volume is fine, see below);
- a host device other than `/dev/net/tun`;
- this computer's GPU (`docker.gpu`, a GPU miner);
- privileged mode, or the capabilities `SYS_ADMIN` or `ALL`, which reach past
  any network namespace;
- terms that forbid proxies or VPNs: `requirements.proxy_prohibited` in the
  catalog, with a link to the provider's own terms;
- terms that forbid running it in a container (`requirements.container_prohibited`).

With today's catalog that rules out EarnApp (its terms), Storj, Sia, Anyone
Protocol, and the GPU miners: SRBMiner-Multi and every Kryptex Pool entry
(Ergo, Pearl, Quai, Quantus, Ravencoin and Xelis).

Some services run only after you tick what they need, in an
[isolated tunnel](#copies-that-need-net_admin-or-net_raw):

- Bitping, after you tick `NET_RAW`.
- Mysterium, through a Tailscale exit node only, after you tick `NET_ADMIN`,
  `/dev/net/tun` and no inbound connections. It carries its traffic over UDP,
  which SOCKS5 and HTTP CONNECT do not pass, so the app refuses it through
  them. Its web UI and its UDP range are not published for a copy.

Some terms forbid proxies or VPNs but leave the risk to you:
`requirements.proxy_risk` in the catalog, with a link to those terms. Such a
service is not refused. Its copy, or its route from the deploy, runs only
after you tick the risk, and the app refuses it without the tick.

Honeygain is the one today. Its help centre strictly prohibits VPNs. It wants
your regular home or mobile connection, and it does not support data-center
IPs. It can suspend the account, and one shared IP can get several accounts
suspended at once:
https://support.honeygain.com/hc/en-us/articles/30688484350492-Does-Honeygain-work-with-VPNs

So a Honeygain copy or route runs only after you tick that your Honeygain
account may be suspended. A copy added before this tick existed keeps running.
Once it stops, it does not start again, by your Start or after a cap reset,
until you add it again with the tick. A copy added with the tick stops and
starts as usual.

## Volumes of its own

A volume holds the device's identity: a key, a wallet, a session. A copy that
shared the original's volume would be the same device on two addresses. So
each named volume of a copy gets its own name, `<volume>-p<proxy id>`. The new
volume starts empty, so the provider sees a new device. This is how URnetwork
and ProxyBase Markets run through a proxy. A service routed through a proxy
from its deploy has no original, so it keeps the volume names of its catalog
entry.

Removing a copy, or the service with its copies, keeps the copies' volumes, so
a copy has the same identity if you add it again. Removing a routed service
keeps its volumes too. Delete them by hand (`docker volume rm`) when you are
done with them for good.

## Editing a proxy

A saved edit (a new password, port, type, auth key or exit node) reaches a copy
the next time the app starts it. Every start by the app, by hand or after a
cap reset or after a reboot, writes the proxy as stored into the tunnel and
resolves its host again. An older tunnel that Docker restarts by itself keeps
the settings it already has. A tunnel still
running on the old settings is stopped with its earner and comes back on the
new ones. To apply an edit to a running copy now, press **Stop**, then
**Start**. If the host no longer resolves, the start stops there, rather than
sending the login to the address it had before.

## Exit IPs

The exit IP a copy shows is the one the tunnel saw when it came up. When a new
copy leaves from an IP where the same service already runs here, or through
another of your proxies, the app warns. If the provider allows one device per
IP, the warning says the copy earns nothing there. Some providers treat a
changing IP as abuse; use sticky sessions where your proxy provider offers them.

## Traffic cap

Optional, off by default. Set a cap in GB (10^9 bytes), the percentage to stop
at, and a reset day (1 to 28) or none for **Reset usage** by hand.

Traffic is counted from the tunnel container's own interface, which every byte
of the earner crosses, including TCP, TLS and WireGuard overhead, so it can
differ from your provider's count. At the threshold every copy through that
proxy is stopped and you get a notice. Only the copies that were running are
marked as stopped by the cap, so a copy you had already stopped stays stopped
after the reset. While the proxy is capped, Start is disabled on its copies:
reset the usage or raise the cap first. A reset starts every marked copy; one
whose start fails keeps its mark, the failure shows once in its events, and the
app tries again every minute until it starts, or until you start or stop it by
hand.

## Tailscale exit nodes

The tunnel runs tailscaled in kernel mode, so a missing exit node means no
traffic, not a leak from your own IP. It also keeps the earner off the tailnet
itself: packets to `100.64.0.0/10`, `fd7a:115c:a1e0::/48` and private ranges are
dropped before they reach tailscaled.

Before you add one:

1. In your tailnet policy, declare a tag in `tagOwners` (for example
   `"tag:cashpilot-proxy": ["autogroup:admin"]`) and allow it to use the exit
   node, for example a grant from `tag:cashpilot-proxy` to `autogroup:internet`.
   Remove or narrow any other rule that matches the tag (a default allow-all
   policy does). The tunnel drops tailnet traffic anyway, but the policy should
   not offer it.
2. Create an auth key that is **reusable**, **ephemeral** and tagged with that
   tag. It must be reusable: the tunnel keeps no state, so every Test, copy and
   restart joins as a new ephemeral node with the same key. If your tailnet
   has device approval on, make the key pre-approved, or every new node waits
   for approval and the tunnel never becomes ready.
3. On the exit node's machine, turn on **Run as exit node**, and approve it in
   the admin console.
4. Add the proxy with the key and the exit node's name or 100.x address. For a
   headscale server, fill in **Login server**.

Keys expire (90 days at most); when one does, every start fails with the key
refused. Create a new key and paste it into the proxy's settings. A leaked
reusable key lets anyone join your tailnet as that tag, which is why it must be
ephemeral, tagged and used for nothing else.

## Where Desktop differs

- **The cap is counted only while the app runs.** The app reads the tunnels'
  counters and checks the cap once a minute, from the window or the tray. While
  it is closed nothing is checked or stopped, so copies can run past the cap.
  When it comes back, the traffic since the last reading is counted, except
  traffic from a tunnel that restarted in the meantime (after a reboot, for
  example), which is lost.
- **The same-exit warning covers this computer only.** It compares the new
  copy's exit IP with this computer's own IP and with the copies through your
  other proxies here. It does not see the services on other machines in your
  fleet, and it skips copies through a proxy ticked **Rotating exit IP**,
  whose sampled IP says nothing about the next connection.
