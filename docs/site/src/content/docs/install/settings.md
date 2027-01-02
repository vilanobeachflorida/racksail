---
title: "The settings file"
description: "Every setting of racksail.toml: where the panel listens, who may reach it, how long it keeps its records, and the rest."
---

Almost everything about a server is set in the panel, where every change is previewed, checked and recorded. A few settings come before the panel, or are about the panel itself: where it listens, who may reach it, the name it's reached at and how long it keeps its records. They live in `/etc/racksail/racksail.toml`, a small [TOML](https://toml.io/) file you edit as root.

The installer writes only the update channel. Every setting left out keeps its default, so a server that needs nothing else has a file as short as this one:

```toml
[updates]
channel = "stable"
```

A server reached by name, from the office network only, might have:

```toml
[panel]
hostname = "panel.example.com"
allow_from = ["198.51.100.0/24", "2001:db8:10::/48", "127.0.0.1", "::1"]

[updates]
channel = "stable"
```

## Changing a setting

Edit the file as root, then restart what reads it:

| Service | Reads |
|---|---|
| `racksail-panel` | Every setting |
| `racksail-edge` | `[edge]` and `[log]` |
| `racksail-agent` | `[log]` |

```sh
sudo systemctl restart racksail-panel
```

Racksail refuses a file it can't follow rather than guess: a setting it doesn't know, such as a misspelled one, a value of the wrong kind, an address that isn't one or a retention below its minimum stops the service from starting, and its log says which setting and why:

```sh
sudo journalctl -u racksail-panel -n 20
```

The `racksail` command reads the file too, when it runs on the server: without `--server` or a profile, it reaches the panel where `panel.listen` says, and trusts the panel's own certificate when it may read it. See [The racksail command](../../api/cli/).

## `[panel]`

| Setting | Default | What it does |
|---|---|---|
| `listen` | `"[::]:8443"` | The address and port the panel serves HTTPS on. The firewall keeps this port open, and the `racksail` command on the server connects to it |
| `hostname` | none | The name people reach the panel at, such as `panel.example.com` |
| `tls_cert` | none | A certificate file for the panel's own port, instead of the panel's own and those the web server gets for it |
| `tls_key` | none | The certificate's private key. `tls_cert` and `tls_key` go together, and both must be readable by the `racksail` user |
| `allow_from` | none | The only addresses and networks that may reach the panel, such as `"198.51.100.0/24"`. Empty lets everyone reach the sign-in page; see [A panel on the internet](../../security/public-panel/) |

The panel starts out with a certificate from the server's own authority, which browsers warn about until the device [is told to trust it](../trust/). It names the server and every address it has, and follows them when they change; people on the internet get one that names only what they opened. Once the server serves a site or an app at a name, the web server serves the panel at the server's shared addresses on port 443 too, and gets a short-lived certificate from Let's Encrypt for each public one, which it renews every few days. The panel's own port serves those certificates as well, so `https://203.0.113.10:8443` no longer brings a warning. A shared address behind NAT gets a certificate for the [public address](../../modules/network/#ip-addresses) it is mapped to. Private addresses and names other than `hostname` keep the panel's own certificate, and so do people who come from a private network to the private address such a public one is mapped to, and every address until the server serves something at a name: the web server doesn't listen on ports 80 and 443 before then, and Let's Encrypt only checks an address there.

Without `hostname`, the panel answers at its addresses only. Give it one, pointed at the server in DNS, and:

- once the server serves a site or an app at a name, the web server serves the panel at that name on port 443 too, with a certificate from Let's Encrypt, which the panel's own port serves as well, so `https://panel.example.com` needs no port and brings no warning;
- what you publish without a host name of its own, such as an app, gets a temporary name under it, such as `web-4k2m9x7q.panel.example.com`, which opens once DNS leads every name under `panel.example.com` to the server too; without a name, or with one like `nas` that no other name goes under, it gets [a port of the server](../../modules/containers/#without-a-host-name) instead;
- browsers are told to use nothing but HTTPS with that name, at every port of it, once it has a certificate they trust; at the server's addresses and at names of your home network they aren't, so an app that speaks plain HTTP at a port of the server still opens there;
- links in notifications, invitations and security alerts lead there; without a name, a panel listening on every address can't tell which of its addresses people use, and its messages go without links;
- passkeys are made for that name, and work at it on port 443, also behind a proxy of yours, and on the panel's own port; without one, they're made for the name the browser used and work on the panel's own port only, and a panel reached at an address can't have any;
- authenticator apps show the name beside the username, and the panel's own certificate names it as well.

`allow_from` refuses requests from anywhere else before anything else happens, signing in included, and the server itself is no exception: list `127.0.0.1` and `::1` to use the panel, or the `racksail` command, from the server. Sites, mail and every other service are unaffected. [Hardening](../../security/hardening/#only-let-your-networks-reach-the-panel) compares it with the allowed addresses of **Settings → Sign-in**, which need no restart.

## `[api]`

| Setting | Default | What it does |
|---|---|---|
| `rate_limit` | `600` | How many requests a minute each signed-in user and each API token may make. `0` turns the limit off |
| `anonymous_rate_limit` | `120` | How many requests a minute each address may make without signing in. The IPv6 addresses of one network (a /64) count as one address. `0` turns the limit off |

A request over the limit answers `429`, with a `Retry-After` header saying how many seconds to wait; see [Limits](../../api/overview/#limits).

## `[retention]`

How long the panel keeps its records. Each is a duration: a number and a unit, `d` for days, `h`, `m` and `s`, as often as needed, such as `90d`, `12h` or `1d12h`.

| Setting | Default | Least | What it keeps |
|---|---|---|---|
| `events` | `90d` | `1d` | The event timeline |
| `audit` | `400d` | `30d` | The audit log |
| `jobs` | `30d` | `1h` | Finished jobs and their logs |
| `change_sets` | `30d` | `1h` | Applied change sets, and so how far back a change can be undone |
| `deliveries` | `30d` | `1h` | Webhook deliveries and the notifications sent, with what the other side answered |

```toml
[retention]
audit = "730d"
change_sets = "90d"
```

## `[webhooks]`

| Setting | Default | What it does |
|---|---|---|
| `allow_networks` | none | Networks that webhooks and notification channels may reach besides public addresses, such as `"10.0.0.0/8"`, or `"127.0.0.1"` for a receiver on the server itself |

Addresses on the server itself, on private networks and link-local ones, a cloud's metadata service among them, are refused unless a network listed here holds them, so a webhook or a channel can't be used to read the server's own services or the network behind it. An address on its own is a network of one. See [Webhooks](../../api/webhooks/#where-deliveries-can-go) and [Notifications](../../notifications/#which-addresses-channels-may-reach).

## `[updates]`

| Setting | Default | What it does |
|---|---|---|
| `channel` | `"stable"` | The release channel the server starts on: `stable`, `beta` or `nightly`. Left out, a beta or nightly build starts on its own channel |

The panel reads `channel` the first time it starts, to set up **Settings → Updates**, and the channel is changed there from then on, as a change you preview. See [Updates](../updates/).

## `[log]`

| Setting | Default | What it does |
|---|---|---|
| `level` | `"info"` | The least important lines logged: `debug`, `info`, `warn` or `error` |
| `format` | `"json"` | `json`, a JSON object a line, or `text`, a line of `key=value` pairs |

Every service logs to the systemd journal, so `journalctl -u racksail-panel` shows the panel's lines. The panel's lines about an API request carry the ID of its `X-Request-Id` header; see [Request IDs](../../api/overview/#request-ids). Requests for the panel's own files are only logged at `debug`.

Nobody can flood the journal from outside: of the lines about requests of people who aren't signed in, failed sign-ins and the web server's trouble with visitors' requests, each service writes 600 at once and two a second after that. When some are left out, a line says how many. The [audit log](../../security/users-and-roles/#the-audit-log) and the [bans](../../modules/network/#bans) don't depend on those lines.

## `[edge]`

| Setting | Default | What it does |
|---|---|---|
| `http` | `"[::]:80"` | Where the edge, the web server in front of every site, serves HTTP |
| `https` | `"[::]:443"` | Where it serves HTTPS and HTTP/3 |

Web hosting opens ports 80 and 443 in the firewall whatever these say, and certificate authorities check the names they issue certificates for on those ports, so change them only when something else on the server takes 80 and 443 and passes requests on to the edge.

## What the file can't set

Where Racksail keeps its files, such as `/var/lib/racksail` and `/srv/racksail/accounts`, and the sockets of the agent and the edge, `/run/racksail/agent.sock` and `/run/racksail/edge.sock`, are fixed. The agent's allowed paths, the installer, the systemd units and the add-ons' sandboxes are all built around them, so a file that moved one would only move the panel's half of it. A `[paths]` table, `agent.socket` or `edge.socket` is refused, with the reason, and the service doesn't start until it's removed. [Storage on a server](../../architecture/overview/#storage-on-a-server) lists the paths.

`racksail dev` doesn't read the file. Its flags choose its addresses and data directory, and it keeps its own files under that directory; see [Try it without a server](../../getting-started/try-without-a-server/).
