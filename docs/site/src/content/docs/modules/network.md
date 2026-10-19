---
title: "Network"
description: "IP addresses and their roles, NAT mapping, gateways and routing, IPv6, bonds, VLANs, bridges, the firewall, brute-force bans, outbound IP per account, reverse DNS and blocklist checks."
---

The network module looks after how the server is reached and what reaches it: its interfaces and addresses, its routes, the bridges VMs and containers attach to, and the firewall in front of all of it. It is required, so it is always on, in every profile.

Find it under **Network** in the navigation. Its screens are **Interfaces**, **IP addresses**, **Routing**, **Firewall** and **Bans**, and **Settings → Network** holds the server's name, the blocklists its addresses are checked against and the failover providers.

## What it does on its first start

The first time the panel starts, the module records what the server already has, and changes none of it:

- the **firewall**, which drops incoming traffic except SSH, on port 22, and the panel, on the port `racksail.toml` names, along with whatever the modules that are on need;
- the **network settings**, with the host name the server has;
- each **address** the server has, marked as configured elsewhere, since the installer's own systemd-networkd file configures it.

The interfaces and routes stay as the installer left them until you configure them here.

## Changes on probation

A change to interfaces, addresses, routes or bridges can cut the server off, so it applies on probation. Once the new configuration is in place, a countdown opens on the network screens: keep the change within 60 seconds, from the browser you made it in, or the server goes back to the configuration before it by itself. Keeping it from the browser is how the panel knows the server can still be reached the new way.

- **Keep the change** keeps it.
- **Go back now** puts the configuration from before back at once.
- If the panel stops answering, wait. When the time runs out, the server goes back by itself, and the panel answers again.

A change that wasn't kept in time shows on the attention inbox and in **Settings → Network**, with **Apply again** to try it once more. Until it is undone or applied again, the panel refuses to apply the same configuration, so it can't cut the server off twice. While a change waits to be kept, other network changes are refused until it is kept or undone.

The countdown is also in the API, for scripts and other clients:

```sh
api=https://panel.example.com:8443/api/v1
auth="Authorization: Bearer $RACKSAIL_TOKEN"
curl -H "$auth" "$api/network/changes/pending"    # the change waiting, with its token and deadline
token=$(curl -s -H "$auth" "$api/network/changes/pending" | jq -r .pending.token)
curl -H "$auth" -X POST "$api/network/changes/pending/confirm" -d "{\"token\": \"$token\"}"   # keep it
curl -H "$auth" -X POST "$api/network/changes/pending/undo" -d "{\"token\": \"$token\"}"      # or go back now
```

## Interfaces

**Interfaces** lists every interface the server has, as it reports them: whether it is up and has a link, its addresses, its MAC address and speed, and what configures it, Racksail or another systemd-networkd file. **Configure** takes an interface over, starting from what it has; Racksail then writes its own systemd-networkd files, named `50-racksail-*`. A file of someone else's with a lower number would win over Racksail's, and the interface is then marked **Overridden by** that file.

An interface Racksail configures is a network card, a **bond** of several cards, in any mode Linux has, such as active-backup or 802.3ad (LACP), or a **VLAN** on a card or a bond. Each takes its addresses from the IP addresses that name it, from DHCP, or both, and router advertisements for IPv6 unless you turn them off.

### Bridges

VMs and containers attach to bridges, which are made for them when they need one, or by you:

| Kind | What it does |
|---|---|
| On the local network | Bridges one of the server's interfaces, which hands its addresses to the bridge. Guests are on the same network as the server. |
| Behind NAT | A private network of its own, with DHCP and router advertisements. Guests reach out through the server's address, and port forwards let traffic in. |
| Isolated | A private network like NAT's, with no way out. |

Bridges are named `rsbr0`, `rsbr1` and so on. One made for a VM or a container gets the first free network from `10.64.0.0/24` on and, when it asks for IPv6, a `/64` of the server's own unique local prefix; one you add names an IPv4 network, an IPv6 `/64` or both, from the private ranges. A NAT bridge turns on IP forwarding, which stays on.

## IP addresses

**IP addresses** lists the server's addresses and what each is for:

| Role | What it means |
|---|---|
| Shared | Used by every site and account that has no address of its own. |
| Dedicated | Belongs to an account or a site, its owner. Web, mail and DNS use it for that owner. |
| Name server | A name server's address, with its name. |
| Mail | The address mail leaves from. |
| Reserved | Kept free, for something outside Racksail. |

- **Outbound** sends everything the account that owns the address sends from it: the account's processes are marked as their traffic leaves, and the firewall rewrites its source address. Only an address that belongs to an account can be its outbound address.
- **Public address** is the address NAT maps a private one to, as on a cloud server behind a provider's NAT. DNS records name the public address.
- **Reverse DNS** is the name the address should have. With the DNS module on, the module keeps the address's PTR record, and a name server address's A and AAAA records, in the zones the DNS module hosts. The screen shows the names the address has and says when they aren't the one it should have.
- **Blocklists**: each address is checked against the DNS blocklists in **Settings → Network** every day, through the server's own resolver, and **Check now** checks it at once. A listed address shows on the attention inbox. A private address is checked by its public address, and one without a public address isn't checked.
- **Move here** asks a failover address's provider to route it to this server.

An address marked as configured elsewhere is only recorded: something else, such as the installer's file, puts it on the server. Unmark it to have Racksail configure it on its interface.

### Outgoing mail

Many providers block port 25 until asked. Every day, and with **Check now**, the server opens a connection to a mail server on port 25, `gmail-smtp-in.l.google.com` unless the settings name another, and the attention inbox says when mail can't leave.

## Routing

**Routing** lists the gateways and routes Racksail configures, and every route the server uses, in every routing table. A route with a **source** network is policy routing: traffic from those addresses leaves through the route's gateway, in a routing table of its own, as with a second uplink or an additional subnet routed to the server. A gateway outside the interface's network, as some providers give, is reached **on the link**.

## Firewall

The firewall is nftables, in a table of its own, `inet racksail`. It drops incoming traffic unless something lets it in, and **What's open** says what does and why:

- the panel itself: SSH and the panel's port;
- the modules that are on, by the ports their manifests name, such as 80 and 443 while the web module is active;
- what resources asked for, such as an app's or a VM's ports, which close when the resource goes;
- your own rules and port forwards.

**Change the firewall** edits the rest:

| Setting | What it does |
|---|---|
| SSH | The port the firewall keeps open for SSH, 22 unless you name another, and the addresses it is reached from. |
| Allow | Addresses and networks always let in, and never banned. |
| Deny | Addresses and networks always kept out. |
| Countries | Countries whose traffic is dropped. |
| Rate limits | New connections to a port beyond a rate, per address, are dropped. |
| Rules | Rules of your own, which come before everything else: accept, drop or reject, by protocol, port, source and destination. |
| Forwards | Ports of the server sent on to a VM or container behind NAT. |
| Log drops | Logs what is dropped, a few lines a minute at most. |

A change that would shut out the address you are connected from is refused. Make it from somewhere else, or leave that address out.

The firewall applies as soon as it changes, and a copy of it loads at boot, from `racksail-firewall.service`, before any interface comes up, so the server is never reachable without it.

### Countries

Blocking a country uses the lists the five regional internet registries publish of which addresses are whose: AFRINIC, APNIC, ARIN, LACNIC and RIPE NCC. They are downloaded while a country is blocked, checked against their MD5 sums, kept on the server and downloaded again every day, and **Refresh country lists** downloads them at once. The screen says how many networks each country has, and when a registry couldn't be reached, the last lists stay in force.

## Bans

Addresses that keep failing to sign in are banned for a while. Watchers read what the server's services log:

| Watcher | Reads | Bans after | For |
|---|---|---|---|
| SSH | sshd's failed sign-ins, but for account users | 5 failures in 10 minutes | 1 hour |
| SFTP | sshd's failed sign-ins of account users | 5 failures in 10 minutes | 1 hour |
| Panel | The panel's failed sign-ins, from the audit log | 10 failures in 15 minutes | 30 minutes |
| Mail | The failed authentications of Postfix, Dovecot and Cyrus | 8 failures in 15 minutes | 1 hour |
| WordPress | Sign-ins to `wp-login.php` that fail, and calls to `xmlrpc.php`, from the web server's access log | 10 failures in 10 minutes | 1 hour |

Each watcher can be turned off or given other numbers in the firewall's settings. With escalation, which is on unless turned off, an address banned again is banned for twice as long each time, up to a week. Addresses on the allow list and on the ban settings' ignore list are never banned.

**Bans** lists who is banned, why and until when. **Ban an address** bans an address or network by hand, for a day unless you say, and **Lift the ban** lets one in again. Bans live in nftables sets with timeouts, so they end by themselves, even while the panel isn't running.

## Settings

**Settings → Network** holds:

- the **host name** and **domain**, which make the server's fully qualified name. Changing them sets the host name and the server's own lines in `/etc/hosts`;
- the **blocklists** addresses are checked against;
- the mail server the **port 25 check** connects to;
- the **failover providers**.

### Failover providers

A failover provider is a cloud account whose floating or failover addresses can be moved between its servers. Add the account, with this server's ID there, and give the address it owns that provider; **Move here** then routes it to this server, as when the server it was on failed:

| Provider | Addresses | Needs |
|---|---|---|
| Hetzner Cloud | Floating IPs of a project | A project API token with read and write access |
| Hetzner Robot | Failover IPs of dedicated servers | A Robot web service user and its password |
| DigitalOcean | Reserved IPs of a team | A personal access token with write access |
| Vultr | Reserved IPs of an account | An API key |
| Linode | IP addresses of an account, in one region | A personal access token with IPs read and write |

Tokens and passwords are kept as secrets, never in the provider's settings or its history. Other modules can add providers through the `provide.failover-ip` hook point.

## What other modules use

Other modules ask the network module for what they need, through the panel's capabilities rather than by changing its resources themselves:

- `network.addresses`, which picks a free address for a site or an account and dedicates it;
- `network.bridges`, which gives a VM or a container a bridge of the kind it asks for;
- `network.firewall`, which opens ports for a resource, and closes them when the resource goes;
- `network.routing`, the routes and gateways the server has.

## Health, metrics and events

The module's health checks say whether the firewall's rules are loaded, whether the brute-force watchers run, and whether a change that wasn't kept was rolled back in time. Its events say when a change waits to be kept, when an address was banned or its ban lifted, when an address was listed on a blocklist or no longer is, when mail can't leave, when the country lists were downloaded again and when a failover address was moved here.

The hook points `system.nftables.ruleset` and `system.networkd.config` let hooks make the firewall stricter and change the network files before they apply; opening the firewall from a hook needs the `core.override` permission.
