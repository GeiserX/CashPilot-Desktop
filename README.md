<p align="center">
  <img src="docs/images/banner.svg" alt="CashPilotClub Desktop" width="100%">
</p>

<p align="center">
  <a href="https://github.com/GeiserX/CashPilot-Desktop/releases/latest"><img src="https://img.shields.io/github/v/release/GeiserX/CashPilot-Desktop?style=flat-square&logo=github" alt="Release"></a>
  <a href="https://github.com/GeiserX/CashPilot-Desktop/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/GeiserX/CashPilot-Desktop/ci.yml?style=flat-square&label=CI" alt="CI"></a>
  <a href="https://scorecard.dev/viewer/?uri=github.com/GeiserX/CashPilot-Desktop"><img src="https://api.scorecard.dev/projects/github.com/GeiserX/CashPilot-Desktop/badge" alt="OpenSSF Scorecard"></a>
  <a href="https://github.com/GeiserX/CashPilot-Desktop/blob/main/LICENSE"><img src="https://img.shields.io/github/license/GeiserX/CashPilot-Desktop?style=flat-square" alt="License"></a>
  <a href="https://github.com/GeiserX/CashPilot-Desktop/releases"><img src="https://img.shields.io/github/downloads/GeiserX/CashPilot-Desktop/total?style=flat-square&logo=github" alt="Downloads"></a>
  <a href="https://github.com/GeiserX/CashPilot-Desktop/stargazers"><img src="https://img.shields.io/github/stars/GeiserX/CashPilot-Desktop?style=flat-square&logo=github" alt="Stars"></a>
</p>

<p align="center"><strong>Every earner, every box, one view.</strong><br><a href="https://cashpilot.club">cashpilot.club</a> · <a href="https://x.com/CashPilotClub">@CashPilotClub on X</a> · <a href="https://discord.gg/UzsZYAh2yk">Discord</a> · <a href="https://github.com/GeiserX/CashPilot/discussions">Discussions</a></p>

> [!IMPORTANT]
> **CashPilotClub Desktop moved to [GeiserX/CashPilot](https://github.com/GeiserX/CashPilot).** From version 4.0.0 on, the desktop app and the server share one repository and one version number.
>
> - **New versions:** the [CashPilot releases page](https://github.com/GeiserX/CashPilot/releases)
> - **Move from 2.x to 4.0:** the [upgrade steps](https://github.com/GeiserX/CashPilot/blob/main/UPGRADING.md#cashpilotclub-desktop-moves-into-this-release)
> - **Stay on 2.3.0 for now** if you use the Secure VM, commands from your server, services through a proxy, or backups of a service's data. Version 4.0.0 [does not have them yet](https://github.com/GeiserX/CashPilot/blob/main/UPGRADING.md#what-the-desktop-app-cannot-do-yet).
> - **Bugs and ideas:** [CashPilot issues](https://github.com/GeiserX/CashPilot/issues)
>
> This repository is archived and read-only. Version 2.3.0 is the last one here and gets no more fixes. Its downloads stay available. The rest of this page describes 2.x.

CashPilotClub Desktop is CashPilotClub as a desktop app for macOS (Apple silicon; Intel from 4.0.0), Windows and Linux. It deploys and tracks the software that earns from your spare bandwidth, compute and disk (bandwidth sharing, DePIN nodes, crypto mining, GPU compute and storage). CashPilotClub can fence the apps it runs off your home network, so they reach the internet and nothing else. It runs as the full CashPilotClub dashboard (Run everything here) or as one more box in a CashPilotClub fleet you already have (Join my CashPilotClub). Earners with a container image run in Docker or Podman, and the app tracks the browser-extension and desktop-only ones.

<p align="center">
  <img src="docs/images/screenshots/02-dashboard.png" alt="CashPilotClub Desktop dashboard" width="80%">
</p>

CashPilotClub Desktop does not update itself: get new versions from the [CashPilot releases page](https://github.com/GeiserX/CashPilot/releases). The Release badge above shows the last 2.x version. What changed in each major version, and the steps to upgrade: [UPGRADING.md](UPGRADING.md).

## Features

- **One-click deploys** -- Pick an earner with a container image from the catalog and the app sets up its container; the wizard helps you install Docker
- **LAN isolation** -- The app can fence earners off your home network, so they reach the internet and nothing else: not your LAN, a tailnet, cloud metadata, this computer or your public IPs ([docs](docs/configuration.md#lan-isolation))
- **One fleet** -- Join your CashPilotClub server as one more box, or be the hub that Docker workers and the [Android companion](https://github.com/GeiserX/CashPilot-android/releases) report to
- **Server commands** -- Your CashPilotClub server (3.0.0 or newer) can deploy, stop and remove services here, behind a switch ([docs](docs/configuration.md#the-server-starts-and-stops-services-here))
- **Real-time monitoring** -- Live earnings, service health, container stats and node uptime, with a menu-bar summary on macOS
- **Activity (opt-in)** -- Which destinations each earner talks to, and whether it reaches into your network or sends mail; remote addresses kept 24 hours ([details](docs/activity.md))
- **Proxied copies** -- Run extra copies through a SOCKS5, HTTP CONNECT or Tailscale exit-node proxy, so one computer earns on several IPs ([docs](docs/proxies.md))
- **Node identities kept safe** -- Removing a service keeps its data, and encrypted backups take one click ([docs](docs/backup.md))
- **Provider grades** -- Every catalog provider gets a letter grade on the web app's published criteria ([how we grade](https://geiserx.github.io/CashPilot/ratings/))
- **Secure VM** -- An opt-in VM for desktop-only earners, fenced off your files and home network, with the fence proven before it goes online. The Mac Secure VM shipped in v2.1.0, and in v2.3.0, the last 2.x release, the Mac is the only platform that has it. It needs a Mac with Apple silicon, macOS 26 or newer and 16 GB of memory installed. Install needs about 65 GB of free disk (60 GiB), which includes the 20 GB macOS download; after that the VM's disk grows as it fills, up to 80 GB. No 2.x release has it for Windows or Linux ([docs](docs/secure-vm.md))
- **Secure storage** -- Credentials encrypted at rest with AES-256-GCM and the master key in the OS keychain; the macOS build is signed and notarized by Apple

## Quick start

1. For a new install, get the newest version from the [CashPilot releases page](https://github.com/GeiserX/CashPilot/releases). The files below are for the [last 2.x release](https://github.com/GeiserX/CashPilot-Desktop/releases/latest). Docker or Podman must be installed; the wizard helps if it is missing.
   - **CashPilotClub Desktop for Windows**: the installer, `CashPilot-Desktop-windows-amd64-setup.exe`. It installs for your account with no admin prompt and adds an uninstaller to Settings > Apps. The portable `CashPilot-Desktop-windows-amd64.exe` runs from any folder and installs nothing. Both use the same data.
     The Windows build is not code-signed yet. SmartScreen may warn: choose More info, then Run anyway. Smart App Control (Windows 11) may block CashPilotClub if Microsoft's cloud check cannot confirm it is safe. It has no exception for one app: the [details](docs/secure-vm.md#the-windows-download-is-not-code-signed) say what you can do then. Check the file against the release's `SHA256SUMS` ([details](docs/secure-vm.md#the-windows-download-is-not-code-signed)).
   - **CashPilotClub Desktop for macOS**: `CashPilot-Desktop-darwin-arm64.zip` for Apple silicon (M1 or newer). It needs macOS 12 or newer. There is no 2.x build for an Intel Mac.
   - **CashPilotClub Desktop for Linux**: `CashPilot-Desktop-linux-amd64.tar.gz`, for x64.
2. Launch the app and pick how it runs: **Run everything here** (it collects your earnings and shows the dashboard) or **Join my CashPilotClub** (paste the block from your CashPilotClub's Fleet page, Add a box; the app tests the connection before it saves anything).
3. Browse the service catalog, deploy containers, and watch earnings from the dashboard or the tray.

Platform notes, system requirements and the full walkthrough are in [Getting started](docs/getting-started.md).

## Supported services

CashPilotClub bundles a catalog of 65 services, 58 active and 7 in beta in six groups: bandwidth sharing, DePIN, GPU compute, crypto mining, storage and sensors (the catalog also carries 13 retired entries, which the app hides and refuses to deploy). Some links below are affiliate/referral links -- see the [disclosure](docs/services.md#disclosure). Read [how bandwidth-sharing works](docs/services.md#before-you-start-how-bandwidth-sharing-works) before you opt in; per-service limits, payouts and caveats are in [docs/services.md](docs/services.md).

- **Docker-deployable:** [AntGain](https://link.antgain.app/L3R06636) (not verified yet), [Anyone Protocol](https://anyone.io), [Bitping](https://app.bitping.com), [Earn.fm](https://earn.fm/ref/GEISYB91), [EarnApp](https://earnapp.com/i/TSMD9wSm), [Honeygain](https://dashboard.honeygain.com/ref/SERGIB4014), [IdlePay](https://idlepay.io/?ref=5896D60E) (not verified yet), [MystNodes](https://mystnodes.co/?referral_code=do7v7YOoBBpbOstKQovX2pUvZYKia4ZhH3QIdNtE), [onocoy](https://console.onocoy.com) (needs your own USB GNSS receiver), [PacketStream](https://packetstream.io/?psr=7xgZ), [ProxyBase](https://peer.proxybase.org/dashboard/signup?referral=nXzS3c6iTO) (not verified yet), [ProxyBase Markets](https://proxybase.xyz/console?ref=cashpilot), [ProxyLite](https://proxylite.ru/?r=KMUPRZIZ), [ProxyRack](https://peer.proxyrack.com/ref/mpwiok3xlaxeycnn5znqlg7ipjeutxyxr6xl7vmn), [Repocket](https://link.repocket.com/b1zM), [Sia hostd](https://docs.sia.tech/provide-storage/setting-up-hostd/docker), [Storj](https://storj.dev/node/get-started/setup), [Swarm (Bee)](https://docs.ethswarm.org/docs/bee/installation/docker), [Traffmonetizer](https://traffmonetizer.io/?aff=2111758), [URnetwork](https://ur.io/c?bonus=1Q3G19)
- **Browser extension / desktop only:** [Blockcast (BEACON)](https://app.blockcast.network/?referral-code=GQ5pYd) (points only, no token yet), [Bytebenefit](https://bytebenefit.io/invited?ref=Brl4z3), [Bytelixir](https://bytelixir.com/r/OYEIRE0VSZBZ), [Dawn Internet](https://infrastructure.finance/validator-extension?code=2QLQV97F), [Deeper Network](https://shop.deeper.network?sca_ref=12020100.q8Vxm3SliA), [Ebesucher](https://www.ebesucher.com/?ref=geiserx), [Grass](https://app.grass.io/register?referralCode=kn8FNEPnUr2tMqE), [Helium](https://helium.com), [Nodepay](https://nodepay.ai/ref/0wzzyznen64j9zx), [Nodle](https://join.nodle.com/p/YDFoLA4iO08LI7igSskPjw), [PassiveApp](https://passiveapp.com/i/bqpC4M), [Sentinel dVPN](https://sentinel.co), [Spide](https://spide.network/register.html?f3bc51), [Teneo Protocol](https://hub.teneo.pro/signup?ref=PSA3BHPJ), [Theta Edge Node](https://thetatoken.org), [Titan Network](https://edge.titannet.info/signup?inviteCode=2GKKJ495), [Trees App](https://api.trees.app/invite/?invite_code=Q73XKFB3), [Uprock](https://link.uprock.com/i/33e8492e), [Wipter](https://wipter.com/register?via=FB1373FBDA)
- **GPU compute:** [Clore.ai](https://clore.ai/register?ref_id=hq5z8kvc), [Flux](https://runonflux.io), [Golem Network](https://golem.network), [io.net](https://io.net), [Nosana](https://nosana.com), [Salad](https://salad.io), [Vast.ai](https://cloud.vast.ai/?ref_id=452772)
- **Crypto mining:** [2Miners ETC](https://etc.2miners.com/help) (unpaid ETC balance), [HeroMiners Kaspa](https://kaspa.herominers.com/?lang=en) (unpaid KAS balance), [Kryptex Pool (Conflux)](https://pool.kryptex.com/?ref=2444cca8) (run lolMiner on your GPU), [Kryptex Pool (Ergo)](https://pool.kryptex.com/?ref=2444cca8) (NVIDIA GPU, balance kept in your Kryptex account), [Kryptex Pool (Ethereum Classic)](https://pool.kryptex.com/?ref=2444cca8) (NVIDIA GPU, balance kept in your Kryptex account), [Kryptex Pool (Monero)](https://pool.kryptex.com/?ref=2444cca8) (CPU, balance kept in your Kryptex account), [Kryptex Pool (Nexa)](https://pool.kryptex.com/?ref=2444cca8) (run lolMiner on your GPU), [Kryptex Pool (Pearl)](https://pool.kryptex.com/?ref=2444cca8) (NVIDIA GPU, balance kept in your Kryptex account), [Kryptex Pool (Quai)](https://pool.kryptex.com/?ref=2444cca8) (NVIDIA GPU, paid to your Quai wallet), [Kryptex Pool (Quantus)](https://pool.kryptex.com/?ref=2444cca8) (NVIDIA GPU, balance kept in your Kryptex account), [Kryptex Pool (Ravencoin)](https://pool.kryptex.com/?ref=2444cca8) (NVIDIA GPU, balance kept in your Kryptex account), [Kryptex Pool (Tari Cuckaroo29)](https://pool.kryptex.com/?ref=2444cca8) (run lolMiner on your GPU), [Kryptex Pool (Tari RandomX)](https://pool.kryptex.com/?ref=2444cca8) (CPU, balance kept in your Kryptex account), [Kryptex Pool (Xelis)](https://pool.kryptex.com/?ref=2444cca8) (NVIDIA GPU, balance kept in your Kryptex account), [OCEAN](https://ocean.xyz/getstarted) (unpaid BTC balance), [SRBMiner-Multi (GPU mining)](https://github.com/doktor83/SRBMiner-Multi/releases) (NVIDIA GPU, fee shown before deploy), [SupportXMR](https://supportxmr.com) (unpaid XMR balance), [unMineable (CPU mining, paid in your coin)](https://unmineable.com/?ref=cashpilot-club) (unpaid balance in your coin), [XMRig (Monero CPU mining)](https://xmrig.com) (fee shown before deploy)

> Dawn Internet's link does not pass the code on. Create the account in the DAWN Validator extension and enter referral code `2QLQV97F` when it asks.

## Documentation

- [Getting started](docs/getting-started.md): modes, downloads, system requirements, Desktop vs Web
- [Configuration](docs/configuration.md): every setting and its default, joining a CashPilotClub server, where secrets live
- [Usage](docs/usage.md): a tour of every screen
- [Activity](docs/activity.md): what the opt-in Activity page reads, keeps and alerts on
- [Supported services](docs/services.md): bandwidth-sharing explained, per-service limits and payouts, disclosure
- [Custom services](docs/custom-services.md): run an image the catalog does not list, and what it may do
- [Secure VM on Windows](docs/secure-vm.md), with a note on the Mac's: what it needs, install, verify and remove, SmartScreen and Smart App Control
- [Proxied copies](docs/proxies.md): run extra copies through a proxy, what cannot, the traffic cap, Tailscale exit nodes
- [IP checks](docs/ip-quality.md): how good each exit address is for earning, from lists checked on this computer, and what is downloaded
- Moving from another tool: [money4band](docs/migrate/money4band.md), [CashFactory](docs/migrate/cashfactory.md), [InternetIncome](docs/migrate/internetincome.md)
- [How it works](docs/how-it-works.md): the full design, grounded in the code
- [FAQ](docs/faq.md): earnings, safety, Docker, crashes, several machines
- [Development](docs/development.md): prerequisites, dev workflow, build, tests
- [For AI agents](https://geiserx.github.io/CashPilot/for-ai-agents/): how an AI assistant can offer CashPilotClub's referral sign-ups to its user

## Related projects

| Project | Type | Description |
|---------|------|-------------|
| [CashPilotClub](https://github.com/GeiserX/CashPilot) | Server | Self-hosted dashboard and Docker worker for every earner and every box |
| [CashPilot-android](https://github.com/GeiserX/CashPilot-android) | Android agent | Watches the earning apps on your phone and reports them to your fleet |
| [cashpilot-mcp](https://github.com/GeiserX/cashpilot-mcp) | MCP server | Gives your AI agent your earnings, your fleet and control of your earners |
| [cashpilot-ha](https://github.com/GeiserX/cashpilot-ha) | Home Assistant | Earnings and service status sensors for your smart home |

## Useful tools & discounts

If you are building or growing a CashPilotClub setup, these tools and discounts pair well with it:

- **[Seeed Studio](https://www.seeedstudio.com/?ref=z9chjIn)** — single-board computers and sensors to run earners at home.
- **[FreshMiners](https://freshminers.com/?ref=35)** — mining hardware for the mining earners.
- **[CoinTracking](https://cointracking.info?ref=G962413)** — track what your earners pay out; **10% off** paid plans with code `G962413`.
- **[CoinLedger](https://coinledger.io?fpr=yzipn7)** — crypto tax forms for your earner payouts; **10% off** with code `CRYPTOTAX10`.
- **[Koinly](https://koinly.io/?via=FFF185D5)** — crypto tax reports from your wallets and exchanges.
- **[BitBox](https://bitbox.swiss/?ref=zqjjajhn)** — a hardware wallet to hold the crypto your earners pay.
- **[Better Stack](https://betterstack.com/?ref=b-kcns)** — uptime monitoring and alerts for the boxes that run your earners.
- More tools and discounts across GeiserX projects: **[geiserx.github.io/referrals](https://geiserx.github.io/referrals/)**.

<sub>Some links above may be affiliate links — if you use them, the author may earn a small commission at no extra cost to you, which helps keep this project maintained. Direct support: [GitHub Sponsors](https://github.com/sponsors/geiserx) · [Buy Me a Coffee](https://www.buymeacoffee.com/geiser).</sub>

## Code signing policy

- **What is signed:** only release builds that GitHub Actions makes from a tagged commit of this repository, with [desktop-release.yml](.github/workflows/desktop-release.yml). No build made anywhere else is signed. Each release asset also has a SHA-256 checksum and a signed build provenance attestation.
- **macOS:** the app is signed with the Developer ID certificate of Sergio Fernández Rubio's Apple developer team and notarized by Apple.
- **Windows:** the builds are not signed yet, so Windows SmartScreen shows a warning on the first run. The project plans to apply to SignPath Foundation for a free code signing certificate.
- **Team:** Sergio Fernández Rubio ([GeiserX](https://github.com/GeiserX)) is the author, the reviewer and the approver. Only he can push a release tag, and each signed release starts with that tag. Outside contributions reach a release only through a pull request that he reviews.
- **Privacy:** CashPilotClub Desktop sends no telemetry or analytics. It connects only where your setup asks it to: the earning services you deploy and their accounts, the container registries of their images, and the CashPilotClub server or workers you pair it with. The earning apps it runs are third-party software with their own privacy policies.

If SignPath Foundation accepts the project, Windows releases will carry this notice: Free code signing provided by [SignPath.io](https://signpath.io), certificate by [SignPath Foundation](https://signpath.org).

## License

[GPL-3.0-or-later](LICENSE). Sergio Fernandez, 2026.

See the [CashPilotClub trademark policy](TRADEMARK.md) for use of the name and logo.
