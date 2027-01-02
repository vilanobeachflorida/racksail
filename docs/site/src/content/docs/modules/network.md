---
title: "Network"
description: "IP addresses and their roles, NAT mapping, gateways and routing, IPv6, bonds, VLANs, bridges, the firewall, brute-force bans, outbound IP per account, reverse DNS and blocklist checks."
---

The network module looks after how the server is reached and what reaches it: its interfaces and addresses, its routes, the bridges VMs and containers attach to, and the firewall in front of all of it. It is required, so it is always on, in every profile.

Find it under **Network** in the navigation. Its screens are **Interfaces**, **IP addresses**, **Routing**, **Firewall** and **Bans**, and **Settings → Network** holds the server's name, the blocklists its addresses are checked against and the failover providers.

## What it does on its first start

The first time the panel starts, the module sets up the firewall and records what the server already has, changing none of it:

- the **firewall**, which drops incoming traffic except SSH, on the port sshd listens on, and the panel, on the port `racksail.toml` names, along with whatever the modules that are active need;
- the **network settings**, with the host name the server has, made into a plain host name and a domain when `/etc/hostname` holds a fully qualified name or capital letters;
- each **address** the server has, marked as configured elsewhere, since the installer's own systemd-networkd file configures it.

The interfaces and routes stay as the installer left them until you configure them here.

## Changes on probation

A change to interfaces, addresses, routes or bridges can cut the server off, so it applies on probation. A NAT or isolated bridge, which nothing is bridged into, can't, so the bridges VMs and containers get come and go at once, without a countdown, even while another change waits or is held after going back; a change that goes back keeps them. Once the new configuration is in place, a countdown opens in front of whatever screen you are on, wherever the change was made: on a network screen, on a resource's own screen, from the command bar, by the assistant or from the command line. Keep the change within 60 seconds, from the browser, or the server goes back to the configuration before it by itself. Keeping it from the browser is how the panel knows the server can still be reached the new way. Everyone who may change the network settings sees the countdown.

- **Keep the change** keeps it.
- **Go back now** puts the configuration from before back at once.
- If the panel stops answering, wait. When the time runs out, the server goes back by itself, and the panel answers again.

A change that wasn't kept in time, or that you went back from, shows on the attention inbox and in **Settings → Network**, with **Apply again** to try it once more. Until you undo the change or apply it again, the panel leaves the network as it is rather than apply the same configuration again, so it can't cut the server off twice, and so does the server, should the panel miss hearing that the change went back; the interfaces, addresses, routes and bridges it touched wait rather than fail, and those it didn't touch carry on. Once the change is undone, the inbox item goes. Network changes made while one waits to be kept wait for it, saying so on their resources: once it is kept or goes back, they are applied with a countdown of their own. A NAT or isolated bridge that comes with such a change doesn't wait: it is applied at once, so the VM or container that needs it starts. Keeping a change keeps only what it applied, never what was made after it.

The countdown is also in the API, for scripts and other clients. Keeping and undoing take an `Idempotency-Key` header, so a retry answers as the first request did, and `?dryRun=true` checks that the change waits without keeping or undoing it:

```sh
api=https://panel.example.com:8443/api/v1
auth="Authorization: Bearer $RACKSAIL_TOKEN"
curl -H "$auth" "$api/network/changes/pending"    # the change waiting, with its token and deadline
token=$(curl -s -H "$auth" "$api/network/changes/pending" | jq -r .pending.token)
curl -H "$auth" -X POST "$api/network/changes/pending/confirm" -d "{\"token\": \"$token\"}"   # keep it
curl -H "$auth" -X POST "$api/network/changes/pending/undo" -d "{\"token\": \"$token\"}"      # or go back now
```

## Interfaces

**Interfaces** lists every interface the server has, as it reports them: whether it is up and has a link, its addresses, its MAC address and speed, and what configures it, Racksail or another systemd-networkd file. **Configure** takes an interface over, starting from what it has: its static addresses become IP addresses Racksail configures, its gateways and routes are recorded as Racksail's, the DNS servers and domains its file named come with it, and it goes on asking DHCP for what DHCP gives it now, all in the change the preview shows. Adding a VLAN on an interface the installer configured takes that interface over the same way; a bridge on the local network needs one Racksail configures already. Racksail then writes its own systemd-networkd files, named `50-racksail-*`. A file of someone else's with a lower number would win over Racksail's, and the interface is then marked **Overridden by** that file.

An interface Racksail configures is a network card, a **bond** of several cards, in any mode Linux has, such as active-backup or 802.3ad (LACP), or a **VLAN** on a card or a bond. Each takes its addresses from the IP addresses that name it, from DHCP, or both, and router advertisements for IPv6 unless you turn them off.

### Bridges

VMs and containers attach to bridges, which are made for them when they need one, or by you:

| Kind | What it does |
|---|---|
| On the local network | Bridges one of the server's interfaces, which hands its addresses to the bridge. Guests are on the same network as the server. The bridge has the interface's MAC address and asks DHCP as the interface did, so the server keeps the address it has. |
| Behind NAT | A private network of its own, with DHCP and router advertisements. Guests reach out through the server's address, and port forwards let traffic in. |
| Isolated | A private network like NAT's, with no way out. |

Bridges are named `rsbr0`, `rsbr1` and so on. One made for a VM or a container gets the first free network from `10.64.0.0/24` on that none of the server's own networks overlaps and, when it asks for IPv6, a `/64` of the server's own unique local prefix; one you add names an IPv4 network, an IPv6 `/64` or both, from the private ranges, and may not overlap a network the server is on. A NAT bridge turns on IP forwarding, which stays on; with IPv6, interfaces that take router advertisements are told to go on taking them, so the server keeps the routes they give.

On the IPv4 network of a NAT or isolated bridge, the server has the first address and the DHCP server hands out the upper half, `.128` to `.254` of a `/24`. The lower half, `.2` to `.127` of a `/24`, is for fixed addresses, which no lease ever takes: VMs' cards get their fixed addresses there, and one in the upper half is refused. On a network larger than a `/16`, the DHCP server hands out the 65,535 addresses after the first 32,768.

**Upgrading a server set up with an earlier build:** its bridges' DHCP servers handed out everything from `.10` of a `/24` on, and fixed addresses could be anywhere in the network. Once the network module writes a bridge's file with the new range, a guest that leased an address from `.10` to `.127` gets one from the upper half the next time it renews its lease, so give a guest that others reach by its leased address a fixed address in the lower half to keep it where it is. A virtual machine with a fixed address in the upper half keeps it, but its next change is refused until that card's address moves to the lower half, which the same change may do.

Guests on a bridge reach each other, so a NAT or isolated bridge made for an account's VMs and containers is that account's alone: another account's get a bridge of their own, and the server's own VMs never share one with an account's. A bridge on the local network is shared by whatever attaches to it, as the network it bridges is. Guests on an isolated bridge reach nothing of the server's but its DHCP. The bridges that container engines and hypervisors running beside Racksail make, such as `docker0`, `br-*`, `podman*`, `incusbr*` and `virbr*`, may send traffic out, which those engines filter further themselves.

## IP addresses

**IP addresses** lists the server's addresses and what each is for:

| Role | What it means |
|---|---|
| Shared | Used by every site and account that has no address of its own. |
| Dedicated | Belongs to an account or a site, its owner. Web, mail and DNS use it for that owner. |
| Name server | A name server's address, with its name. |
| Mail | The address mail leaves from. |
| Reserved | Kept free, for something outside Racksail. |

- **Outbound** sends everything the account that owns the address sends from it: whatever runs in the account's part of the server, as its own user or another, such as a service with a user of its own or the helpers of rootless containers, is marked as its traffic leaves, and the firewall rewrites its source address when it leaves through the address's interface. Traffic that stays on the server, such as to a database on `127.0.0.1`, or goes out another way, keeps its source. Only an address that belongs to an account can be its outbound address.
- **Public address** is the address NAT maps a private one to, as on a cloud server behind a provider's NAT. DNS records name the public address.
- **Reverse DNS** is the name the address should have. With the DNS module on, the module keeps the address's PTR record, and a name server address's A and AAAA records, in the zones the DNS module hosts. The screen shows the names the address has and says when they aren't the one it should have.
- **Blocklists**: each address is checked against the DNS blocklists in **Settings → Network** every day, through the server's own resolver, and **Check now** checks it at once. A listed address shows on the attention inbox. A private address is checked by its public address, and one without a public address isn't checked.
- **Move here** asks a failover address's provider to route it to this server.
- **Dedicating** an address to an account, a reseller or a site, or freeing it, is recorded as `network.address.assigned`, with whom it went to and whom it left, and what both of them run is applied again, so what they make of where they are reached follows it: web hosting points the names of the sites concerned, those of the site itself or of the account or reseller it belongs to, at the address, and back at the shared one once it is freed, and their temporary names follow too. [Mail](../mail/) does the same for an address dedicated to an account's outgoing mail: the account's mail domains send from it and their SPF records name it, until it is freed and they go back to the server's own address for mail.
- The addresses dedicated to an account, or to one of its sites, apps or VMs, count as the account's **dedicated IP addresses** in its plan's usage.

An address marked as configured elsewhere is only recorded: something else, such as the installer's file, puts it on the server. Unmark it to have Racksail configure it on its interface.

### Outgoing mail

Many providers block port 25 until asked. Every day, and with **Check now**, the server opens a connection to a mail server on port 25, `gmail-smtp-in.l.google.com` unless the settings name another. On a server with the [mail](../mail/) module, the attention inbox says when mail can't leave.

## Routing

**Routing** lists the gateways and routes Racksail configures, and every route the server uses, in every routing table. A route with a **source** network is policy routing: traffic from those addresses leaves through the route's gateway, in a routing table of its own, as with a second uplink or an additional subnet routed to the server. A gateway outside the interface's network, as some providers give, is reached **on the link**.

## Firewall

The firewall is nftables, in a table of its own, `inet racksail`. It drops incoming traffic unless something lets it in, and **What's open** says what does and why:

- the panel itself: SSH and the panel's port;
- the modules that are active, by the ports their manifests name, such as 80 and 443 while the web module is active; they close when the module is no longer active;
- the edge, which opens 80 and 443, and 443 over UDP for HTTP/3, for each thing it publishes at a name, such as an app or webmail, and 80 and 443 for each certificate it keeps for a service, such as mail's, whatever modules are on; they close when the last of them goes, unless an active module's manifest keeps them open. What it publishes [at a port of the server](../containers/#without-a-host-name) in place of a name opens that port alone. The panel under its hostname and at the server's addresses opens nothing of its own: the edge serves it only while it serves something else at a name;
- what resources asked for, such as an app's or a VM's ports, which close when the resource goes. What an account's resource opens to every address is open on the addresses the account is reached at: its own dedicated addresses when it has some, and the shared ones otherwise, never another account's;
- your own rules and port forwards.

**Change the firewall** edits the rest:

| Setting | What it does |
|---|---|
| SSH | The port the firewall keeps open for SSH, 22 unless you name another, and the addresses it is reached from. |
| Allow | Addresses and networks always let in, and never banned. |
| Deny | Addresses and networks always kept out, from port forwards too. Connections they have open are cut off. |
| Countries | Countries whose traffic is dropped. |
| Rate limits | New connections to a port beyond a rate, per address, are dropped. |
| Rules | Rules of your own: accept, drop or reject, by protocol, port, source and destination. They come after the deny and allow lists, bans, countries and rate limits, and before what is open. |
| Forwards | Ports of the server's addresses sent on to a VM or container behind NAT. What VMs and containers send to the same port elsewhere goes where it was going. |
| Log drops | Logs what is dropped, a few lines a minute at most. |

Forwarded traffic passes the same deny list, bans, countries, rate limits and rules as traffic for the server itself, which see the port and address it arrived for. What a container engine running beside Racksail forwards into a container, as Docker Engine does for an app's published port, is held to the networks the port's opening names too, as the server's own ports are. What a forward sends on that was addressed to the server's loopback network is dropped, so a port a container engine publishes on `127.0.0.1` stays the server's alone, whatever the allow list says.

A change that would shut out the address you are connected from is refused: denying it or a network it is in, a rule that drops it, blocking the country it is in, and banning it by hand. Make it from somewhere else, or leave that address out. Blocking a country before the country lists are downloaded is refused too, since the panel can't yet tell where you are.

The firewall applies as soon as it changes, and a copy of it loads at boot, from `racksail-firewall.service`, before any interface comes up, so the server is never reachable without it.

### Countries

Blocking a country uses the lists the five regional internet registries publish of which addresses are whose: AFRINIC, APNIC, ARIN, LACNIC and RIPE NCC. They are downloaded while a country is blocked, checked against their MD5 sums, kept on the server and downloaded again every day, and **Refresh country lists** downloads them at once. The screen says how many networks each country has, and when a registry couldn't be reached, the last lists stay in force.

## Bans

Addresses that keep failing to sign in are banned for a while. Watchers read what the server's services log:

| Watcher | Reads | Bans after | For |
|---|---|---|---|
| SSH | sshd's failed sign-ins, but for account users | 5 failures in 10 minutes | 1 hour |
| SFTP | sshd's failed sign-ins of account users | 5 failures in 10 minutes | 1 hour |
| Panel | The panel's failed sign-ins, as they happen, but for those a [lockout](../../security/sign-in/#lockouts-and-rate-limits) refuses without looking at the password | 10 failures in 15 minutes | 30 minutes |
| Mail | The failed authentications of Postfix, Dovecot and Cyrus | 8 failures in 15 minutes | 1 hour |
| WordPress | Sign-ins to `wp-login.php` and through `xmlrpc.php` that fail, which the edge, the web server in front of every site, logs; one XML-RPC call can count many | 10 failures in 10 minutes | 1 hour |
| SMB | The sign-ins to shares Samba refuses for a wrong password or user name, from its audit log | 20 failures in 10 minutes | 30 minutes |
| WebDAV | Requests to shares over WebDAV whose password or user name the WebDAV server refuses, which the edge logs, since the WebDAV server sees every request come from the edge | 20 failures in 10 minutes | 1 hour |

File sharing clients try a saved password again by themselves, often several requests at once, so the SMB and WebDAV watchers take more failures to ban; the shares module locks each share user out after fewer, and these watchers slow down trying one password across many share users. Sign-ins Samba refuses because the share user is locked out don't count, since Samba doesn't check their password; the edge can't tell those from wrong passwords over WebDAV, so there they count. A share user who tries what a share doesn't allow them, such as writing to a share they may only read, is refused without counting. Programs reaching a service over the server's own loopback addresses are never banned.

Sign-ins at a website that another site's page sends don't get anyone banned, since any page can have its visitors' browsers send some that fail. The web server counts those by themselves: past ten that fail, it turns away the ones that come from other sites' pages, one more being let through every six minutes, while the site's own sign-in page works as ever.

A share user who is turned off counts differently over the two. Samba checks their password first and refuses the sign-in only once it was right, so over SMB that refusal guesses nothing and doesn't count, while a wrong password does. The WebDAV server doesn't know a turned-off share user at all, so each of their requests is refused as a wrong user and counts: a device that keeps signing in over WebDAV as someone turned off gets its address banned, until the share user is turned on again or the device stops.

Where a share lets guests in, Samba lets a computer that signs in with a name it doesn't know in as the guest, as Windows does with the name of whoever uses it. Samba still logs that name as refused first, so the SMB watcher waits a few seconds for the guest's session that follows on the same connection, and counts the name only when none does. Shares then also log the sessions Samba sets up, the share users' own included, which is how the watcher sees the guest's. Samba writes a record of more than 4095 bytes, such as one with a long computer name, over several lines; the watcher reads what happened and where from in the first, so a long name hides nothing.

Each watcher can be turned off or given other numbers in the firewall's settings. With escalation, which is on unless turned off, an address banned again is banned for twice as long each time, up to a week. Addresses on the allow list and on the ban settings' ignore list are never banned. An IPv6 address counts, and is banned, with the `/64` it is in, since one customer is given a whole network to pick addresses from; the ban settings can name another size, from `/48` to `/128`.

A banned address is cut off from the whole server, and so are the connections it has open, to the server and through port forwards, since someone could go on guessing over one of those. Connections the server opened itself go on, and so does everything of addresses on the allow list: put your own there if you would rather not have a password mistyped too often close your SSH sessions.

**Bans** lists who is banned, why and until when, by address, IPv4 first. **Ban an address** bans an address or network by hand, for a day unless you say, and **Lift the ban** lets one in again. Bans live in nftables sets with timeouts, so they end by themselves, even while the panel isn't running.

Each ban is an event and a record in the audit log. Past 200 in an hour, all of them are still made and listed, but one event a minute says how many there were, so that someone with a large block of addresses can't push everything else out of either.

## Settings

**Settings → Network** shows the server's name and checks, which **Change** edits, and the failover providers:

| Setting | What it does |
|---|---|
| Host name | The server's name, which with the domain makes its fully qualified name. Changing either sets the host name and the server's own lines in `/etc/hosts`. |
| Domain | The domain the server's fully qualified name ends in. |
| Blocklists | The DNS blocklists the server's addresses are checked against. |
| Mail check server | The mail server the port 25 check connects to. |
| Failover providers | The cloud accounts whose floating or failover addresses can be moved to this server, below. |

### Failover providers

A failover provider is a cloud account whose floating or failover addresses can be moved between its servers. Add the account, with this server's ID there, and give the address it owns that provider; **Move here** then routes it to this server, as when the server it was on failed:

| Provider | Addresses | Needs |
|---|---|---|
| Hetzner Cloud | Floating IPs of a project | A project API token with read and write access |
| Hetzner Robot | Failover IPs of dedicated servers | A Robot web service user and its password |
| DigitalOcean | Reserved IPs of a team | A personal access token with write access |
| Vultr | Reserved IPs of an account | An API key |
| Linode | IP addresses of an account, in one region | A personal access token with IPs read and write |

Tokens and passwords are kept as secrets, never in the provider's settings or its history. Other modules and add-ons can add providers through the `provide.failover-ip` hook point; an add-on declares the `failover-ip` capability.

## What other modules use

Other modules ask the network module for what they need, through the panel's capabilities rather than by changing its resources themselves:

- `network.addresses`, which picks a free address for a site or an account and dedicates it;
- `network.bridges`, which gives a VM or a container a bridge of the kind it asks for;
- `network.firewall`, which opens ports for a resource, and closes them when the resource goes, and routes what arrives on a resource's own interfaces, such as a VPN's peers, through the server.

The firewall the network module keeps is the panel's own server's. On a [multi-server](../cluster/) installation, the cluster opens the ports of what runs on another server in that server's firewall, but nothing routes there, so a resource that runs on another server can't have its traffic routed, and an opening that routes for one that has moved there since says its routes aren't applied.

What these make for something an account or a reseller owns, such as an app's openings, a VM's bridge or a site's dedicated address, is made with the request of whoever changes that resource, account owners and resellers included, though only a server admin changes the server's network otherwise. It is made only for what the same request changes, so nobody can have anything made for another account's resources or the server's own. What an owner's request makes stays the owner's: an opening only on the addresses the account is reached at, its own or the shared ones, and on the shared ones only on a port that SSH, the panel, an active module or another account's opening doesn't use, though what the edge publishes for different accounts shares its HTTP and HTTPS ports, which it answers on for all of them; a port forward only on addresses dedicated to the account, and only to a bridge its resource is attached to; a seat only on a NAT or isolated bridge of the account's own; and an address only if it is free. Anything more takes a server admin. When the resource goes, what was made for it goes too: its openings close, its addresses are free again and it leaves its bridges, a bridge made for it going with the last that used it. A VM that drops one of its network cards leaves that card's bridge at once and stays on the others. The module that asked takes them back with the resource, and the network module releases whatever is left once the removal is applied, and every day what went another way. The network module also tells the monitoring module what it runs: the firewall and the brute-force watchers.

## Health, metrics and events

The module's health checks say whether the firewall's rules are loaded, whether the brute-force watchers run, and whether a change that wasn't kept was rolled back in time. Its events say when a change waits to be kept, when an address was banned or its ban lifted, when an address was listed on a blocklist or no longer is, when mail can't leave, when the country lists were downloaded again, when a failover address was moved here and when an address was dedicated or freed.

The hook points `system.nftables.ruleset` and `system.networkd.config` let hooks make the firewall stricter and change the network files before they apply. Opening the firewall from a hook needs the `core.override` permission: opening or forwarding a port, letting an address in or taking one off the deny list, letting an interface reach the server's services, taking away a ban set, a blocked network, a rule that drops or a rate limit, raising a limit, and adding a rule that accepts or reordering the rules.
