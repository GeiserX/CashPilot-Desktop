# IP checks

Providers pay by the address they see. A home line earns. A datacentre, VPN or Tor address earns little, and some providers refuse it. CashPilotClub Desktop rates each address your earners leave from, so you can see which ones are worth running on.

It rates:

- **this computer's line**: its public address, shown on the Fleet page on this computer's card. The address comes from the lookup that LAN isolation, the heartbeat to a joined server and the replies to workers that report to this computer already make (api.ipify.org, at most once an hour). IP checks make no lookup of their own, so the line appears once that lookup has run, and goes again when no lookup has found the address for two hours: the computer may be on another line by then. With LAN isolation off, no server joined and no worker reporting here, that lookup never runs: the line is not shown, and the check before a deploy still says it cannot check the connection.
- **each proxy's exit**, on its card on the Fleet page, and **each proxied copy's exit**, on its row. This is the address the tunnel sees from inside, which is the address the provider sees. For a rotating proxy it is the exit of its last test.

A private, CGNAT, loopback or tailnet address is not an exit and gets no rating.

The rating is made on this computer, from lists it downloads in bulk. **IP checks never send an exit address to a lookup service.** Desktop has no online lookup service and needs no API key. A joined server still gets the exit addresses this computer reports to it, as it did before IP checks.

## The badge

The badge reads like `Home line · fair 63` or `Datacentre · poor 27`. The first word is the strongest finding: a Tor exit reads "Tor exit" whatever else is true, then a VPN, then the kind of network. Hover the badge to see the reasons and the network the address belongs to.

| Verdict | Means |
|---|---|
| Good | A home line confirmed by the machine itself. Desktop has no such confirmation of its own today, so a home line reads fair. |
| Fair | The network is on no datacentre or VPN list, so it is likely a home line, but the lists cannot confirm it. A network whose name reads like a hosting company is fair too: a name can mislead. |
| Poor | A datacentre range, a VPN, a Tor exit, or an address on Spamhaus DROP or on 3 or more threat feeds. |
| Not rated yet | Nothing to go on: the lists are not downloaded yet, or no network in the table holds the address. |

The number (0 to 100) sits inside its verdict's band: good 70 to 100, fair 40 to 69, poor 0 to 39. More and stronger findings give a lower number. The rules and the number are the same as on the CashPilotClub server.

"Not rated yet" never means "clean". A list that is not downloaded counts as "not checked".

## Before a deploy

A service that needs a home line used to say that CashPilotClub cannot check what kind of connection you have. When this computer's line has a rating, the check before a deploy says what the rating says instead. A poor line marks the service as likely to earn less. A fair line cannot be confirmed as a home line, so the connection type stays on the list of what was not checked.

## Turn it on or off

Settings > IP checks:

| Choice | What it does | What is downloaded |
|---|---|---|
| **Local lists** (default) | Rates each exit from the lists below. | The lists below. |
| Off | No ratings. | Nothing for IP checks. The network table still downloads while Activity is on. |

The choice is saved as `ipChecks` in `config.json` ([configuration](configuration.md)).

## What is downloaded, and who receives what

Each download is a plain HTTPS request for the whole list. The list host learns only that this computer downloaded the list, from its own address, as with any update check. It never receives an exit address, a proxy, or anything else about your setup.

| List | Host | How often | License |
|---|---|---|---|
| Network table (AS number, network name, country) | iptoasn.com | weekly | PDDL 1.0 (public domain) |
| Datacentre and VPN ranges and networks ([X4BNet/lists_vpn](https://github.com/X4BNet/lists_vpn)) | raw.githubusercontent.com | daily | MIT, built from [IPLocate](https://www.iplocate.io/) data (CC BY-SA 4.0) |
| Tor exits ([Tor Project bulk exit list](https://check.torproject.org/torbulkexitlist)) | check.torproject.org | every 6 hours | CC0 |
| Hijacked and criminal ranges and networks ([Spamhaus DROP and ASN-DROP](https://www.spamhaus.org/blocklists/do-not-route-or-peer/)) | www.spamhaus.org | daily | Free to use, with credit to Spamhaus |
| Addresses on 3 or more threat feeds ([stamparm/ipsum](https://github.com/stamparm/ipsum), level 3) | raw.githubusercontent.com | daily | Unlicense |

The app looks once an hour whether a list is due, starting half a minute after it opens, and only while IP checks are on. The network table is the one the Activity page uses: one copy, one download.

## How the lists are kept

- Downloaded over HTTPS only. A redirect to plain HTTP is refused before it is followed.
- Capped: 16 MB per file, 2,048 characters per line, 2 million entries per list. A network wider than /8 (IPv4) or /16 (IPv6), or an AS number out of range, is a bad line and is never stored. A list with too many bad lines, or fewer entries than any real copy has, is refused.
- Each list is built into a temporary file and then moved into place (`ipq-<list>.sqlite` in the [data directory](configuration.md#where-the-data-lives)). A failed download keeps the previous copy and is tried again the next hour.
- The window and the background helper share a lock for the lists and another for the network table, so only one of them downloads each.
