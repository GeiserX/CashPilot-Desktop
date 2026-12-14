# catalog-overlay

`services/` is a vendored copy of the [CashPilot web catalog](https://github.com/GeiserX/CashPilot/tree/main/services).
The web repository is the source of truth: it is where a new provider is added, where
a dead one is retired, and where the capabilities and environment a container needs
to actually earn are worked out and verified. Desktop copies it; Desktop does not
edit it.

This directory holds everything Desktop keeps that the web catalog does not. Nothing
else may differ. If you need a change to a service, make it in the web repository and
sync it back.

## Syncing

```bash
make catalog-sync                        # fetch GeiserX/CashPilot@main and rewrite services/
make catalog-check                       # report drift, change nothing
go run ./cmd/catalogsync -src ../CashPilot   # use a local checkout instead of fetching
```

`services/` is then regenerated: every web file is copied byte for byte, the overlay
below is applied, and any file the web catalog no longer ships is deleted. Review the
resulting diff and commit it.

A scheduled weekly workflow (`.github/workflows/catalog-drift.yml`, also runnable on
demand) runs the check and fails loudly when the two have parted. It deliberately
does not run on pull requests: a change in the web repository is not a reason to
block an unrelated Desktop PR.

## The three operations

The sync copies upstream bytes verbatim and then applies exactly three kinds of edit.
None can touch a field it was not pointed at, which is the point — a
general-purpose "merge this over that" is how a vendored copy silently acquires
differences nobody declared.

### `image-pins.yml` — digest pins

Desktop pins every live service's image to an immutable `@sha256:` digest;
`TestServiceImagesArePinned` in `internal/catalog` enforces it. Since December 2026
the web catalog pins every live image itself, so this file holds no pins today. It
stays for a new live entry that arrives with a floating image: the sync refuses that
entry until a pin is declared here.

The sync replaces the one physical line carrying `docker.image`, located by parsing
the YAML rather than by matching text. It fails when:

- a pin's repository or tag differs from the web entry's image — upstream moved or
  re-tagged it, and holding the old digest would run a retired build that looks
  healthy and earns nothing;
- a live web entry carries a floating image and no pin is declared here;
- a pin exists for a slug that is gone, retired, or already pinned upstream.

One entry keeps its tag somewhere else: `anyone-protocol` carries an untagged
`docker.image` in the web catalog plus the legacy `docker.tag: "0.4.10.2-r1"` key. The guard reads that key as
the entry's tag, so its pin names the tag too
(`drumsergio/cashpilot-anyone:0.4.10.2-r1@sha256:...`). The tag is there so an
upstream re-tag stops the sync instead of leaving Desktop on the previous build while
the entry claims otherwise.

### `append/**` — Desktop-only blocks

A file here is appended verbatim to the vendored file of the same relative path,
after one blank line. When the web catalog has no such file, the overlay file becomes
the entry on its own, which is how a Desktop-only service would be carried.

### `holds.yml` and `hold/**` — held web files

Sometimes the web file is wrong, a web PR fixes it, and that PR has not merged yet.
A hold keeps Desktop on its own version of that one file until then. The held file
is the whole file, kept at `hold/<path in the web repository>`: a catalog entry
(`hold/services/bandwidth/repocket.yml`) or a vendored single
(`hold/app/importers/sources.yml`). Pins and appends still apply on top of it.

Each hold in `holds.yml` names the web PR that carries the fix and the sha256 of the
web file it answers. The sync fails when:

- the web file changed: the web PR merged (drop the hold), or the web changed
  something else in that file (rebuild the held file on the new web file and update
  `web_sha256`);
- the held file equals the web file: the hold does nothing;
- the web file is gone, or a held file and its declaration do not match.

To rebuild a hold, start from the web file, re-apply the fix, and take
`go run ./cmd/catalogsync -hold-sha <web checkout>/<path>` as the new `web_sha256`.
The hash is over the file with CRLF line endings turned into LF, as the sync
compares it, so an LF and a CRLF checkout give the same value. A plain
`shasum -a 256` of a CRLF checkout gives a value the sync rejects.

## Declared deltas, today

| Delta | Where | Why |
| --- | --- | --- |
| `native:` block on mysterium | `append/bandwidth/mysterium.yml` | Desktop can run a service as a supervised native process with no container runtime. The web app deploys through Docker on a worker and has no such runtime. |
| `guest:` block on wipter and passiveapp | `append/depin/wipter.yml`, `append/depin/passiveapp.yml` | Marks the desktop-only apps that may run inside the Secure VM (`docs/design/secure-windows-vm.md`). The web app has no Secure VM. |
| `guest.macos:` blocks on wipter, grass, teneo and theta-edge | `append/depin/*.yml` | How each app installs and signs in inside the macOS Secure VM (`docs/design/secure-macos-vm.md`). |
| `guest.refused:` on honeygain, uprock, spide and noderr | `append/bandwidth/honeygain.yml`, `append/depin/uprock.yml`, `append/bandwidth/spide.yml`, `append/depin/noderr.yml` | Keeps an app out of every Secure VM: Honeygain and UpRock by their terms, Spide and Noderr because their apps are unsigned. |
| `native:` and `guest:` schema documentation | `append/_schema.yml` | Documents the fields above. |
| Repocket deploys with `RP_API_KEY` alone, and the import mapping reads no `RP_EMAIL` | `hold/services/bandwidth/repocket.yml`, `hold/app/importers/sources.yml` | The pinned 1.2.0 image reads `RP_API_KEY` alone. The web catalog still requires `RP_EMAIL`. Web fix: CashPilot #1319. |
| Bitping mounts its volume at `/root/.bitpingd` | `hold/services/bandwidth/bitping.yml` | bitpingd keeps its session there. The web catalog mounts `/root/.bitping`, so a recreate loses the session. Web fix: CashPilot #1321. |
| Honeygain pays PayPal and gift cards, not crypto | `hold/services/bandwidth/honeygain.yml` | JumpTask ended JMPT payouts on 2026-08-10. Web fix: CashPilot #1321. |

## Fields Desktop reads differently

| Field | What Desktop does | Why |
| --- | --- | --- |
| `docker.fence_gated` | A deploy is refused unless the earner joins the fenced network (`internal/runtime/lanfence.go`), and the compose export refuses the service. The container gets restart policy `no`, as on the web, and Desktop starts it itself, only right after it has applied the fence: at app start, on every fence check, when isolation is turned on, and from a guard that looks every 30 seconds for a node that is down (`internal/runtime/fence_gated_start.go`). A node whose start Docker refused is left to the five-minute fence check. A stop from the dashboard is recorded and stays a stop until Start or a deploy. A node deployed with `unless-stopped` is switched to `no` in place by the first check; one that is down then with no start error is recorded as stopped. Until that first check has succeeded, the old policy still holds: if the computer restarts before it, or the switch fails, Docker can start the node before the fence is back. A failed switch is shown as the fence's error on the dashboard and is tried again at every check. Turning isolation off stops the node before the fence's drops go, and Start refuses it until isolation is on again. | The web worker starts the node the same way, from its own guard. One difference stays: Desktop is an app, so while neither the window nor its background service runs, nothing starts the node. After a reboot it stays stopped until CashPilot starts, and the dashboard shows it as waiting for the fence. |
| `docker.health_signals[].restart` | While the signal holds, Desktop restarts the service's first copy, at most once every 6 hours, and never one the owner stopped while its logs were read (`internal/health/windowed.go`, `internal/services/auto_restart.go`). | Desktop judges windowed signals on the first copy only; copies 2..N and proxied copies get no windowed check, so nothing finds them stuck. The web app checks and restarts every copy it deployed. |
| `docker.traffic_stall` | Compares the bytes each running copy sent per hour with the median of the service's other copies on this computer, and alerts when one copy sent less than the share of that median in each of the last whole hours the block asks for, while the median stayed at or above its floor (`internal/stall`, `stall_alerts.go`). The alert shows in Alerts and Needs attention, once per copy, and clears when the copy carries traffic again, is stopped or is gone. It never restarts anything. | The web app runs the same rule over every box of the fleet (`app/traffic_stall.py`). Desktop sees only its own copies, so it needs two copies of the service here, and proxied copies are not compared (their traffic is not in the usage graphs). |
| `obligations` | Evaluated into the dashboard's Money waiting panel (`internal/obligations`), with Done, Snooze and Mute. The state lives in the `obligation_state` table. While this computer is joined to a CashPilot server, the server owns the reminders and the panel says so. | The engine is a port of the web app's `app/obligations.py`, with the same three `when` forms and the built-in cash-out nudge. Desktop decodes the vendored catalog without the web loader, so the engine skips what the loader would drop: a bad `when`, a `url` that is not https on the service's own domain (website, cash-out dashboard or signup link), and bad `warn_days`. Two web parts are not here. Desktop sends no push, because it has no alert channel. It has no reminder before a saved credential expires, because it does not track credential ages (`app/credential_expiry.py`). |
| `cashout.min_fixed` | Read and not used. | The web app uses it to say a payout looks overdue: a fixed-minimum service held the balance above its minimum for a week and no payout arrived (`app/payout_findings.py`). That finding reads on-chain payout receipts, which Desktop does not collect, so Desktop has no overdue finding. |
| `collector.account_setting_optional` | Read and not used. | The web app uses it to give a collector's default endpoint its own earnings series before any setting is saved (`account_setting` in `app/collectors/__init__.py`). Its one user is Storj, and Desktop already does the same for Storj's default `http://localhost:14002` in `accountSelector` (`internal/collectors/account.go`). |
| `device_link.id_shape`, `device_link.id_shape_unique` | Read and not used. Desktop masks no device id. | The web app masks a claimable device id in every text shown to anyone but the owner: other roles, the read-only feed, pushed alerts. Desktop has no such reader. Its notices and container logs show only in the owner's own window, and the fleet API and the pairing heartbeat carry slugs and status, not text. |

## Files Desktop reads beside the services

| File | Why |
| --- | --- |
| `_ratings.yml` | The published grading method. `internal/catalog/rating.go` grades each provider's `rating` block from it, the same way the web app does (`app/ratings.py`). It is embedded in the binary with the service files; without it every provider shows "Not rated yet". |

There are no Desktop-only service entries. `vast-ai` used to be one and now exists
upstream, so it is synced like everything else.
