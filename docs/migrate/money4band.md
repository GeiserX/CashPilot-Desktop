# Moving from money4band

CashPilotClub Desktop can read money4band's config and bring your service logins
over, so you do not type them again. You check everything before CashPilotClub
saves it. The CashPilotClub web app has the same import, with the same rules but
one: a value with spaces at either end is trimmed there, as its deploy form
trims what you type, and marked to retype here.

## Before you start

Stop money4band on this computer before you deploy the same services from
CashPilotClub. Two copies behind one connection earn as one, and the same EarnApp
or ProxyRack device id must not run twice. Use **Stop apps stack** in
money4band's menu, or run `docker compose down` in its folder. If you set up extra proxy
instances, stop each of them too.

The device ids come over with your config, so the same rule holds across machines.
If money4band runs on another computer with the same config, stop it there too, or
leave EarnApp and ProxyRack unticked in this import.

## Which file to use

Use `config/user-config.json` in your money4band folder. money4band writes it
when you run **Setup Apps**, and it holds exactly what you typed. The `.env`
next to it is generated from that file and also works, as does the hand-edited
`.env` of money4band 3.x.

Prefer the JSON file. In a `.env`, Docker Compose expands `$` in unquoted
values, so a password with `$` in it is not what the file shows. CashPilotClub does
not guess: it asks you to retype that value.

## How to import

1. Open **Settings**, then **Import** under **Import from another tool**.
2. Add `user-config.json`, or paste its text. Leave the tool on "Tell from the
   files", or pick money4band.
3. Press **Check what comes over**. Tick the services you want and fill in any
   value marked missing.
4. Press **Save the ticked services**, then **Deploy** each one from the same
   page, or later from the catalog: the deploy form opens with the saved values.
   If you will bring back Mysterium's old identity, do not deploy Mysterium
   yet: see [Mysterium](#mysterium) below.

## What comes over

Field names come from money4band's
[user-config template](https://github.com/MRColorR/money4band/blob/3bfafb1d9a738aac11f2049d6f2c3515ff783bb8/template/user-config.json)
and the `.env` names its
[generator](https://github.com/MRColorR/money4band/blob/3bfafb1d9a738aac11f2049d6f2c3515ff783bb8/utils/generator.py#L535-L545)
writes (`<APP>_<FLAG>`, for example `REPOCKET_APIKEY`).

| money4band app | CashPilotClub service | What comes over |
|---|---|---|
| `earnapp` | EarnApp | device id (`uuid`), so your linked device keeps earning |
| `honeygain` | Honeygain | email, password |
| `iproyalpawns` | IPRoyal Pawns | email, password |
| `packetstream` | PacketStream | CID |
| `traffmonetizer` | Traffmonetizer | token |
| `repocket` | Repocket | API key |
| `earnfm` | Earn.fm | API key |
| `proxyrack` | ProxyRack | API key, device UUID |
| `proxylite` | ProxyLite | user id |
| `bitping` | Bitping | email, password |
| `mystnode` | Mysterium | turned on; see the Mysterium note below |

An app you turned off in money4band shows up unticked. An app that is off and
holds nothing but the template's placeholders (`yourHONEYGAINMail`) and port
lists is left out, so an untouched `user-config.json` gives an empty table.

These apps are listed but not brought over:

| money4band app | Why |
|---|---|
| `proxybase` | money4band runs ProxyBase's old client with a user id. CashPilotClub runs the current one, which needs the Access Token from proxybase.org. |
| `urnetwork` | money4band keeps a session token. CashPilotClub signs URnetwork in with your email and password. |
| `grass` | Grass runs as a browser extension. CashPilotClub only tracks it, with the access token from the Grass dashboard. |
| `gradient`, `dawn`, `teneo`, `titan`, `spide`, `wipter` | CashPilotClub tracks these, but there is no container to deploy. |
| `packetshare`, `peer2profit`, `speedshare` | No longer available. |

Any other app is listed as "CashPilotClub has no such service".

## What never comes over

- **Device name.** CashPilotClub names the device itself. Your old devices stay
  listed as offline in each provider's dashboard until you remove them there.
- **Proxies.** Add each one in the Proxies section of the Fleet page, then run
  copies of your services through it; adding a proxy starts nothing by itself.
  Saving an import starts nothing either. A proxied copy needs the same service
  deployed on this computer first, and deploying it runs it on this computer's
  own connection, so a service that must never use that connection should stay
  unticked.
- **Watchtower and notifications.** CashPilotClub updates its own containers.
- **money4band's dashboard and its ports.**

## A service you already set up in CashPilotClub

If a service already has values saved in CashPilotClub, the import keeps them and
only fills fields that are empty. The page tells you which values it left as
they were. Change them in the deploy form if you want the imported ones.

If a value saved here differs from the file and the import would also fill an
empty field of the same service, the import stops and saves nothing, so one
service never ends up with half of two logins. Fix that service in Settings
first, then import again.

## Earnings tracking

CashPilotClub keeps one set of values per service, read by both the container and
the earnings tracking. For Honeygain, IPRoyal Pawns and Bitping the container
login is also the account login, so tracking works as soon as you save. Other
services need an earnings login the container never uses (the Repocket account
email and password, which the import does not bring over; an EarnApp browser
cookie); add it in the deploy form, or from **Settings > Earnings Collection**.

## Mysterium

Importing turns Mysterium on, but CashPilotClub starts a new node with a new
identity. The old node's keystore and any unsettled earnings stay in
money4band's `.data/mysterium-node` folder
([app-config.json](https://github.com/MRColorR/money4band/blob/3bfafb1d9a738aac11f2049d6f2c3515ff783bb8/config/app-config.json)).
Automatic settlement runs once the old node holds 5 MYST unsettled
([Cashing out](https://geiserx.github.io/CashPilot/guides/mysterium/#cashing-out)
in CashPilotClub's Mysterium guide). You can also trigger a manual settlement from
NodeUI's **Settle now** button — including for balances below 5 MYST (standard
settlement/network fees apply) — so you do not need to keep the old node running
or retain its identity just to wait for automatic settlement. Otherwise, keep the
old node running until that last settlement reaches your wallet, or keep the
identity as below.

To keep the old identity instead, put that folder into CashPilotClub's
`mysterium-data` volume before you deploy Mysterium. money4band and CashPilotClub
both keep the node's data at `/var/lib/mysterium-node`. This works only when
CashPilotClub runs Mysterium on Docker on this computer, and the `docker` command
reaches that same Docker. Stop money4band's node first: one identity must not run
twice.

The volume must be new. Docker reuses a volume that already exists, with no error,
so check first:

```bash
docker volume inspect mysterium-data
```

It must answer `no such volume`. If it prints a volume, `mysterium-data` already exists: stop here and read step 2 of
[Restore a backup from the command line](../backup.md#restore-a-backup-from-the-command-line)
first. If the volume is absent, run these in money4band's folder (add `sudo` to `tar`
and `rm` if it cannot read a file). The `umask 077` keeps the keystore archive
readable only by its owner (`0600`), chaining with `&&` stops before creating
the volume if `tar` fails or produces a partial archive, and the final `rm -f`
deletes the temporary keystore archive once copied:

```bash
(umask 077 && tar -C .data -cf mysterium-node.tar mysterium-node) \
  && docker volume create mysterium-data \
  && docker run --rm -i --network none -v mysterium-data:/var/lib/mysterium-node \
       alpine:3.22 tar -x -C /var/lib < mysterium-node.tar \
  && rm -f mysterium-node.tar
```

If `tar` fails, remove any partial `mysterium-node.tar` (with `sudo rm -f` if you
used `sudo`) and fix file permissions before retrying. These are step 2 of that
page, with the tar made from money4band's folder.

If Desktop runs Mysterium on Docker and you have a passphrase-protected
`.cpbackup` of the identity instead, from CashPilotClub's web app or Desktop,
stop money4band's node first. You can save the import, but do not deploy
Mysterium or create its volume: either one makes the restore refuse. Then choose
**Settings > Restore from a backup** ([Restore from the app](../backup.md#restore-from-the-app)).
The restore creates the node and starts it once the LAN fence holds. Desktop
cannot restore a native Mysterium node this way, and a public-key backup needs
the [command line](../backup.md#restore-a-backup-from-the-command-line).

A 3.x `.env` cannot tell whether you ran Mysterium: its template always
lists the dashboard port. From a 3.x file Mysterium is not imported, so add
it from the catalog if you ran it.

## Safety

- Nothing in the file is run or expanded, and no address in it is fetched.
- The file is read once and not kept. What you save is stored encrypted, like
  every other credential in CashPilotClub.
- Secrets are shown only as "set" on the page.
