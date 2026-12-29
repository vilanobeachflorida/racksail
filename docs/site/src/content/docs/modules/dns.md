---
title: "DNS"
description: "Zones, records, DNSSEC, templates, secondaries, nameservers and glue, and reverse zones."
---

The DNS module makes this server the name server of your domains. It runs [Knot DNS](https://www.knot-dns.cz/), which answers for your zones and signs them with DNSSEC, and [Unbound](https://nlnetlabs.nl/projects/unbound/), a local resolver that the server and its services ask about the rest of the internet. Everything is a resource you change through a preview: zones, records, name servers, secondaries and the module's settings, each with its history and undo.

Turning the module on installs nothing yet. Knot DNS and Unbound are installed the first time you add a zone.

## Zones

A zone holds a domain's records: `example.com` and the names below it, such as `www.example.com` and `mail.example.com`. Open **DNS** in the sidebar to see your zones, each with its records, whether it's signed and its state.

To add one, choose **Add a zone**, type the domain and choose who it belongs to: an account, or the server itself for the server's own names. The preview shows the zone and the records it starts with, which come from the default records in the DNS settings:

| Name | Type | Value |
|---|---|---|
| `@` | A | the zone's IPv4 address on this server |
| `@` | AAAA | the zone's IPv6 address on this server |
| `www` | CNAME | the zone itself |

Choose **Start empty** to leave them out. Sites that use a zone add the records they need themselves, and keep them up to date; those records show a lock in the editor, with a link to what keeps them.

A zone is either served by this server, which signs it, or by an outside DNS service, such as one an add-on connects to. The second kind is described in [Outside DNS services](#outside-dns-services).

A zone can sit inside another zone on this server, such as `shop.example.com` inside `example.com`, when both belong to the same account; the zone above then delegates the name to it. A zone inside or around another account's zone is refused, since the server would answer for that account's names, unless an administrator, who may manage both accounts, adds it. So is a zone over a name another account's site or mail domain uses, a site's temporary address among them, or around it: the zone would decide where that name points and keep its owner from changing their own site. The server's own name, which sites' temporary addresses are under, and the domains above it are only an administrator's to make zones of. A name with a CNAME record in the zone above can't become a zone of its own until the CNAME is gone. Names under `.invalid`, `.localhost` and `.onion` can't be zones at all: resolvers never ask name servers about them, so such a zone could never answer. Neither can a public suffix, a name others register their domains under, such as `co.uk` or `com.au`: its registry hands those out, and a zone there would take them from everyone else on the server. A domain a company hands out names under, such as `github.io`, only an administrator can add, for a server that runs it.

From the command line:

```sh
racksail dns zone create --name example.com --scope acct_01j9…
racksail dns zone list
```

## Editing records

![A signed zone's records, with those the mail module keeps for its domain marked as kept for another resource](../../../assets/screenshots/dns-zone.png)

The **Records** tab is the zone's editor. Records are edited where they are, in the table: choose the pencil to change one, **Add a record** for a new one and the bin to mark one for deletion. Names are relative to the zone: `@` is the zone itself, `www` is `www.example.com`. Typing the full name works too; it's shortened as you leave the field. Values are written as a zone file writes them, without the final dot:

| Type | Example value |
|---|---|
| A | `203.0.113.10` |
| AAAA | `2001:db8::10` |
| CNAME | `example.com` |
| ALIAS | `lb.example.net` |
| MX | `10 mail.example.com` |
| TXT | `v=spf1 mx -all` |
| SRV | `10 5 5060 sip.example.com` |
| CAA | `0 issue "letsencrypt.org"` |
| NS | `ns1.example.net` |
| PTR | `host.example.com` |
| TLSA | `3 1 1 2a3f…` |
| HTTPS | `1 . alpn="h2,h3"` |
| SVCB | `1 svc.example.com alpn="h2"` |
| DS | `12345 13 2 2a3f…` |

A record without a TTL has the zone's, which is the server's default of an hour unless the zone sets another.

Nothing changes while you edit. A bar at the bottom counts what you added, changed and deleted; **Preview the change** shows them as one change, which you apply in one go and can undo in one go from the zone's **History** tab. If someone else changes the zone's records meanwhile, the editor says so and offers to load them.

The **History** tab lists the changes to the zone's records and settings, newest first, as far back as the panel keeps them, with who made each and **Undo** for those that can still be undone, when you may undo everything they changed. An action such as **Roll the key-signing key** or **Notify secondaries** changes no settings, so there is nothing of it to undo. **Show older changes** reads further back.

### The linter

The editor checks the records as you type, the way Knot DNS and resolvers would read them. Errors are what the zone would refuse to serve, and you fix them before applying; warnings are worth a look but may be meant. It finds, among others:

- a CNAME at the zone's own name, or a CNAME beside other records of the same name
- the same record twice
- records that point at a name the zone doesn't have, at a CNAME, or at a name without an address where one is needed, such as a mail server
- more than one SPF record at a name, which makes mail servers ignore all of them
- a DMARC record anywhere but `_dmarc`
- records below a delegated name, which aren't served
- records of one set with different TTLs
- a name server inside the zone without an address

### ALIAS records

A CNAME can't be at a zone's own name, since that name has the zone's SOA and NS records. To point `example.com` at a name elsewhere, such as a load balancer, use an ALIAS record. The panel looks its target up every few minutes, through the server's resolvers rather than `/etc/hosts`, and the zone serves the target's addresses in its place, so it works with every resolver. Only addresses the internet reaches are served: private, loopback and link-local addresses the target has are left out, since they mean nothing elsewhere.

## Templates

**Add from a template** adds the records a service needs, such as a mail provider's MX, SPF, DKIM and autodiscover records. Templates come from the catalog: Google Workspace, Microsoft 365, Fastmail, Proton, Zoho and iCloud. A template asks for what differs per customer, such as a verification code or a DKIM key, shows the records it adds, marks those the zone has already, and adds them as one change you preview and can undo.

The catalog is fetched by the marketplace module, so turn that module on to see templates.

## DNSSEC

Zones this server serves are signed with DNSSEC from the start, with ECDSA P-256 keys unless the DNS settings or the zone choose another algorithm. Knot DNS signs every change at once, renews signatures before they expire and rolls the zone-signing key over every 90 days, all by itself.

For resolvers to trust the signatures, the domain's registrar has to publish the zone's DS record. The **DNSSEC** tab shows it, whole and in the parts registrars ask for:

| Part | Example |
|---|---|
| Key tag | `40001` |
| Algorithm | `13 (ECDSAP256SHA256)` |
| Digest type | `2 (SHA-256)` |
| Digest | `2A3F4C5D…` |

Copy them into the DNSSEC settings of your registrar. Until then the zone is signed but resolvers treat it as unsigned, which is safe.

The key-signing key, which the DS record names, only rolls over when you ask: choose **Roll the key-signing key**, or set how often in the zone's settings. The new key is published next to the old one and waits for its DS record: the attention inbox and the zone say so, with the new DS record to give the registrar. Knot DNS checks the parent zone and carries on once the record is there; **Confirm the DS record** tells it so sooner. The zone stays signed the whole time.

Turning DNSSEC off for a zone removes its signatures. Remove the DS record at the registrar first, or resolvers that check DNSSEC stop finding the domain.

## Name servers and glue

For the internet to ask this server about a domain, the registrar where the domain is registered has to name this server's name servers. The **Name servers** tab lists the ones to set for the zone.

The server's name servers are set in **Settings → DNS**, such as `ns1.example.net` and `ns2.example.net`, with their addresses; they are the server's own addresses unless you give others. When a name server is inside a zone this server serves, such as `ns1.example.com` for `example.com`, resolvers can't find it without its address, so the registrar also needs a host record for it, sometimes called glue or a child name server. The **Name servers** tab lists those with their addresses, ready to copy.

Resellers can have vanity name servers of their own, such as `ns1.their-brand.example` and `ns2.their-brand.example`: other names for this server's name servers, which they set under **Name servers** in their reseller settings (see [Hosting](../hosting/#resellers)). Their customers' zones name those instead of the server's, in their NS records and on their **Name servers** tab, and publish `hostmaster` at the domain of those names, such as `hostmaster@their-brand.example`, as their contact, so nothing in them names the server. The names point at the addresses the server sets aside for name servers, or, when it sets none aside, at the reseller's own addresses or the shared ones, as the records the hosting module makes for them do. When the zone of the names is on this server, such as `their-brand.example`, its **Name servers** tab lists the host records its registrar needs.

Changing the server's or a reseller's name servers, or adding or changing a secondary, publishes every zone that names them again, the zones of each server together, and each zone's **Name servers** tab shows the new name servers and host records once its file is published, moments after the change is applied. Until then the zone says it waits to be published again. Set the new ones at the registrar once you have applied the change, and keep the old ones answering until the registrar's change has reached resolvers.

**Check the delegation** asks the parent zone's name servers what they have for the zone: which name servers they name, the host records of those inside it and the DS records, and compares them with what they should be. It then asks each name server whether it answers for the zone and which serial it serves. It asks servers outside this one, so it only runs when you choose it.

```sh
racksail dns zone delegation zone_01j9…
```

## Propagation

After a change, resolvers keep the old answer until its TTL runs out. The **Propagation** tab, or the radar button of a record, asks the zone's name servers and four public resolvers, Cloudflare, Google, Quad9 and OpenDNS, what they answer for a name and type, and marks each answer as up to date, different or missing. It sends questions to servers outside this one, so it only runs when you ask. For account owners, it and the delegation check and scans only ask servers on the internet and this server itself: a name server whose address is on the networks behind the server shows as an error instead.

```sh
racksail dns zone propagation zone_01j9… --name www --type A
```

A record's own propagation is checked by its ID, which asks the four public resolvers about that record's name and type and nothing else, and leaves out the zone's name servers. The assistant checks propagation only this way: a name it could make up would reach whichever servers answer for that name, and the zone's name servers, which whoever edits the zone names, would learn which record it was led to check. The public resolvers still ask the servers the zone is delegated to whenever their copy runs out, so a zone's owner can still see when its records are looked up, as anyone who runs a domain's name servers can.

```sh
racksail dns record propagation rec_01j9…
```

## Importing a zone

To move a domain to this server, **Import a zone** brings its records from where it's hosted now:

- **Zone file**: paste or upload a file in the RFC 1035 format, as BIND and most DNS hosts export it.
- **Zone transfer**: ask the current name server for the zone with AXFR. It has to allow transfers to this server. If it signs transfers, give its TSIG key; it's used for this transfer only and isn't kept. Account owners can transfer from servers on the internet only; administrators can also reach servers on the networks behind this one, such as the old server on a home network.
- **Scan of public records**: look up the zone's own name and common names, such as `www`, `mail`, `autodiscover` and the DKIM selectors of well-known mail providers, in public DNS. A scan can't see names nobody guesses, so prefer a file or a transfer when you can.
- **Outside DNS service**: read the records an outside service holds, through a connection.

The panel reads the records and lints them before anything changes. Choose the ones to bring; the zone's SOA and NS records stay behind, since this server sets its own. Records it can't keep, such as types it doesn't serve, are listed with the reason. The import creates the zone with its records, without the default records, as one change you can undo. When the zone is here already, the records are added to it, and you can choose to remove those people added that the import doesn't have; records other parts of the panel keep stay either way.

One import brings in at most 5,000 records, so its preview comes back while you wait. For a larger zone, split its file and import the parts one after another: the first creates the zone, and each of the others adds its records to it.

Once applied, the import's records are in the zone at once, and its job publishes the zone's file with all of them first, so the zone answers with them within moments. The job then goes through the records one by one to record that each is served, which for thousands of them takes several minutes, about ten for 5,000; its progress shows in the change's notice and with the panel's jobs. When the job is done, the panel's timeline gets a `dns.zone.imported` event saying how many records came in and from where, which webhooks and automations can act on. An import that is only previewed, or whose job fails, sends none.

The zone file of a zone this server serves can be downloaded from its screen, as Knot DNS loads it before signing, so another server can import it too.

```sh
racksail dns zone export zone_01j9… > example.com.zone
```

## Secondaries

A secondary name server copies your zones and answers for them too, so the domains keep working when this server can't be reached.

- **Cluster servers**: another server of the cluster copies every zone through a catalog zone, which tells it which zones there are as they come and go.
- **Outside services**, such as Hurricane Electric's free secondary DNS: add one in **Settings → DNS → Secondaries** with its addresses, the names it answers as and the TSIG key its transfers are signed with. It copies every zone, or the ones you list.

A single zone can also have secondaries of its own, in its **Secondaries** tab. Their name servers are added to the zone's NS records, and their addresses are told whenever the zone changes. Account owners name secondaries on the internet; only the server's administrators can name addresses on the networks behind it. **Notify secondaries** tells them at once. When the secondary service signs its transfers, give the key's name and the key it uses, or choose **Make a key** for a new one and give that to the service too. The name is part of every signed transfer, so it has to be exactly the one the service has. Key names are shared by the whole server, across every account's zones and the administrators' secondaries: a name holds one key, and whoever uses it first keeps it, so when another zone or secondary already uses the name with a different key, pick another name with the service. Zones that share a key change it together, in one change. A key Knot DNS can't use, shorter than 16 bytes for example, is refused when you save it, and only ever holds up the zone it belongs to.

## Reverse zones

A reverse zone says which names the addresses of a block you own have, such as `113.0.203.in-addr.arpa` for `203.0.113.0/24`, which mail servers check before they accept mail. Address blocks belong to whoever runs the server, so administrators add reverse zones, for the server or for an account that was given a block. **Add a reverse zone**, on the zones screen or as **Add a reverse DNS zone** in the command bar, takes the block, an IPv4 `/8`, `/16` or `/24`, an IPv6 prefix of whole nibbles or a smaller IPv4 block, and can add PTR records for this server's addresses in it. The block's provider then delegates the reverse zone to this server's name servers.

```sh
racksail dns zone reverse --block 203.0.113.0/24 --addresses --scope server
```

### Blocks smaller than a /24

Reverse names go by whole octets, so a provider that routes you a smaller block, such as `203.0.113.8/29`, keeps the `/24`'s reverse zone and points each of your addresses' names at a zone of your block's own, as [RFC 2317](https://www.rfc-editor.org/rfc/rfc2317) describes: `9.113.0.203.in-addr.arpa` becomes a CNAME of `9.8-29.113.0.203.in-addr.arpa`, and the provider delegates `8-29.113.0.203.in-addr.arpa` to your name servers. Providers choose that zone's name, such as `8-29` or `8-15` in front of the `/24`'s reverse zone; give it in **Zone name** when you add the block, or the panel names it as RFC 2317 suggests. Its PTR records are named by the last octet of their address, such as `9`, and records other parts of the panel keep for an address in the block go there too. When the `/24`'s reverse zone is on this server as well, it points the block's addresses at the block's zone itself.

```sh
racksail dns zone reverse --block 203.0.113.8/29 --name 8-29.113.0.203.in-addr.arpa --addresses --scope server
```

## Certificates for wildcard names

Certificates for wildcard names, such as `*.example.com`, are proved through DNS. When a zone on this server serves the name, the panel publishes the certificate authority's challenge record in it, Knot DNS serves it signed at once, and the record goes away once the certificate is issued. Each challenge is recorded in the audit log and the zone's events.

## Outside DNS services

A zone can also be served by an outside DNS service, such as a cloud provider's, through an add-on that provides it. Add a connection in **Settings → DNS → Connections to DNS services** with the provider and its credentials, then add a zone served by that connection. Racksail keeps the zone's records at the service: records you edit, records sites keep and certificate challenges. **Send records again** sends every record to the service, replacing what differs there. Signing and name servers are then the service's. Deleting such a zone here stops Racksail keeping it; the service keeps the zone with the records it has.

## The local resolver

Unbound answers the server's own questions about other domains, checking DNSSEC as it goes, and knows the server's own zones, those that belong to the server rather than to an account, without asking the internet. Accounts' zones are looked up the way the rest of the internet looks them up, through their registrar's delegation and with DNSSEC checked: anyone with an account can add a zone for any name, and the server's mail and sites shouldn't take that zone's word for it. The server's own resolver settings point at it while the module runs, and the ones it had before come back when the module is turned off. In **Settings → DNS** you can forward its questions to resolvers of your choice instead of asking the internet's name servers directly, keep the server's own resolver settings, or turn it off.

Unbound takes port 53 on the loopback addresses, so it runs once Knot DNS knows which addresses to answer on: the server's own, from the network settings, or those listed under **Listening**. Until then Knot DNS answers on every address and the server keeps its own resolver, systemd-resolved, which leaves port 53 to it meanwhile.

Knot DNS also asks for the DS records of zones whose key-signing key waits for one, every hour until the parent zone has it: through the local resolver while it runs, otherwise through the resolvers the settings forward to, or else through [Quad9](https://quad9.net/)'s public validating resolvers, `9.9.9.9` and `149.112.112.112`. To have it ask others, list them under **Forward questions to** in the local resolver's settings, which you can fill in while the resolver is off too.

## Settings

**Settings → DNS** holds what the server's zones share:

| Setting | What it does |
|---|---|
| Name servers | The names zones put in their NS records, and their addresses. |
| Zone defaults | The TTL, contact email and signing algorithm zones have unless they choose their own. |
| Records of new zones | The records a new zone starts with. `{ipv4}` and `{ipv6}` stand for the zone's addresses on this server, `{zone}` for its name and `{hostname}` for the server's name. |
| Local resolver | Whether Unbound runs, where it forwards questions and whether the server uses it. While it's off, the resolvers it would forward to are those Knot DNS asks for DS records. |
| Listening | The addresses Knot DNS answers on; all of the server's when left empty. |

A zone's own **Settings** tab sets its TTL, contact, name servers, DNSSEC, key lifetimes and SOA timers.

## What the module keeps

Zones and their records are in each account's backups with their signing keys, so a restored zone keeps its DS record and nothing changes at the registrar. Restoring a zone that is still there brings its records back as the backup has them: those deleted since come back, and **Replace what is there** also sets back those changed and removes those added since. Records Racksail keeps for sites, mail and the rest stay theirs, and a record that would clash with one of them now stays out. Knot DNS writes the keys into its own storage, and the panel carries them into the backup, so the backup's directory doesn't have to be one Knot DNS can reach. Backups go on while DNS is turned off: as it stops, Knot DNS writes every signed zone's keys into its storage, and those are the keys backups get until it starts again. Keys restored while DNS is off are loaded when it's turned on again, and backups made meanwhile have them. The server's DNS settings, name servers and secondaries are in the server's own backups. The portable account archive carries each zone with the records people added, which another panel imports; it signs the zone with keys of its own, so give the registrar the new DS record after moving.

Metrics of Knot DNS, such as the requests it answers by protocol and response code, the zones it serves and those waiting for a DS record, are in the monitoring module, and the health of Knot DNS and Unbound is on the panel's status.
