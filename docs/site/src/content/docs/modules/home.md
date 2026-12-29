---
title: "Home extras"
description: "UPS monitoring, WireGuard VPN, Headscale, Wake-on-LAN, dynamic DNS, hardware sensors and single sign-on for apps."
---

The Home extras module gathers what a server at home needs beyond its services: a UPS that shuts it down cleanly in a power cut, a WireGuard VPN and a Headscale mesh network to reach home from anywhere, Wake-on-LAN for the other machines, dynamic DNS for a connection whose address changes, the hardware sensors, and sign-in for the apps you run. **Home extras** in the sidebar shows each feature at a glance, with what to set up next. Their own screens are where you'd look for them: the VPN, the mesh network, dynamic DNS and Wake-on-LAN under **Network**, the UPS and the sensors under **Monitoring**, and app sign-in under **Marketplace**, or all of them under **Home extras** while those modules are off.

Nothing is installed until a feature is set up. The first UPS installs Network UPS Tools, the first VPN WireGuard's tools, the mesh network Headscale and the sensors lm-sensors. Removing the last UPS, VPN or the mesh network stops what it ran and takes its configuration away; removing the module uninstalls what it installed.

## UPS

A UPS is reached one of three ways:

- **USB**, plugged into this server. NUT's `usbhid-ups` driver finds it by itself; with several UPSes of one model, the vendor ID, product ID or serial number picks each out.
- **Serial**, plugged into one of this server's serial ports, with the driver its maker's protocol needs, such as `apcsmart` or `blazer_ser`, and the port, such as `/dev/ttyS0` or a link under `/dev/serial/by-id`.
- **Another machine's NUT server**, such as a Synology or a QNAP that the UPS is plugged into: its host name or address, its port when it isn't 3493, the UPS's name there and the user and password Racksail signs in with, such as `monuser` on a Synology.

Each UPS says what it powers. One that powers **this server** shuts it down before its battery runs out: when the battery runs low, or sooner, a number of seconds after the power goes out, when **Shut down after** is set. One that powers **other equipment** is watched and reported on, and never shuts the server down; nor does the server shutting down for another UPS turn its outlets off or tell the machines watching it to shut down. With several UPSes, the server shuts down when those that power it can't keep it up any more.

The shutdown doesn't wait for the panel. NUT's own `upssched` hands each event to `racksail ups-event`, which leaves it for the panel to report and, when a UPS has been on battery as long as its settings allow, starts the shutdown at once with `upsmon -c fsd`. **Shut down now** on a UPS plugged into this server that powers it does the same by hand.

A UPS's **Readings** tab shows what NUT reports now: whether it runs on line power or its battery, the battery's charge, how long it would last at the present load, the load and the voltages. While the power is out, the inbox says so with the time the server shuts down, and a UPS that asks for a new battery gets an item of its own. Every event NUT reports, on battery, on line power again, low battery, lost connection and the rest, is on the event timeline, so a rule can send a notification for it.

### Sharing a UPS with other machines

A UPS plugged into this server can be **shared**, so a NAS or another server powered by it shuts down too. Each machine signs in as the UPS's own monitoring user, named after it with `-monitor`, such as `rack-monitor`, with the password you set; that user can watch the UPS but never raise its shutdown. The firewall lets NUT's port, 3493, in from the networks you name, or from the private networks when you name none, and closes it again when sharing stops.

## WireGuard VPN

A VPN is a WireGuard interface served by systemd-networkd, `wg0` unless you name another, on UDP port 51820 unless you choose another. The firewall lets its port in from the networks peers may connect from, or from anywhere. Its settings choose:

- **Endpoint**, the name or address peers connect to, such as `home.example.com`, which a dynamic DNS name can keep current.
- **Network**, the addresses inside the tunnel: the server takes the first and peers the rest, from `10.8.0.0/24` unless you choose another, with an IPv6 network as well if you like. It can grow around its peers later, such as to `10.8.0.0/16`, but not move away from them, since their devices are set up with their addresses.
- **What goes through the tunnel**: everything a peer sends, or only the networks you list, such as your home network `192.168.1.0/24`.
- **What peers reach**: this server and everything it reaches, the home network and the internet included, or this server alone. Peers that reach past the server are routed by the firewall, which lets their traffic through from the VPN's interface and sends it on behind the server's own address, the way it does for virtual machines on a NAT bridge. A VPN therefore takes its addresses from a private range, such as `10.8.0.0/24`, or `fd42:8::/64` for IPv6.
- **Resolvers** peers use while connected, such as your router, and how often they send a keepalive, every 25 seconds unless set.

The server's private key is made on the server, and the panel's file operations can neither read it nor put another key in its place. Only the VPN's own operations and backups reach it. Backups keep it with the rest of the server's data, encrypted with the backup key, so whoever holds that key can read it from a backup; a restore puts back only the key the backup holds.

### Peers

The **Peers** tab lists a VPN's peers, whether each is connected, from where, when it was last heard from and how much it sent. **Add a peer** makes its keys on the panel and shows its configuration once the change is applied: as text, as a file to save and as the QR code the WireGuard apps on phones scan. Its private key is shown that once and kept nowhere. A peer can also be added with a public key a device made itself; its **Configuration** tab then has the configuration without the private key, for the device to fill in.

**New keys** on a peer's **Configuration** tab replaces its key pair and preshared key, such as when its phone was lost: its old keys stop working once the change is applied, and its new configuration is shown once. Turning a peer off keeps it without letting it connect. Deleting a VPN deletes its peers with it, and undoing the delete brings them all back.

## Mesh network

The mesh network is a Headscale server that devices running Tailscale join, so they reach each other wherever they are, without opening a port at home. Headscale is installed from its project's release, checked against the SHA-256 Racksail pins for each architecture, under `/opt/racksail/runtimes/headscale`; it runs as a user of its own and answers on loopback, and the edge serves it with HTTPS at the host name you give, such as `mesh.example.com`.

Devices relay through Tailscale's public DERP servers when they can't connect directly, or through one Headscale runs here, which opens UDP port 3478. They find each other by name under a domain of yours, `mesh.home.arpa` unless set.

People join devices as **mesh users**. A mesh user's name, display name and email address are set when you add them: Headscale keeps them as it made the user, so changing one means removing the user and adding them again, and their devices join again with new keys. A user Headscale had before you added them keeps the details it had, and shows as degraded, saying so, until you do.

A mesh user's **Keys** tab makes pre-auth keys: for one device or several, for as many hours as you choose, and ephemeral, so their devices leave once offline, if you like. A key is shown once, with the command that joins a device:

```sh
tailscale up --login-server https://mesh.example.com --auth-key <the key>
```

The **Keys** tab then lists the user's keys by the part Headscale shows of them, such as `hskey-auth-Xy3kT0q9LmZa`, with whether a device used each and when it expires, and **Expire** stops one working. The mesh network's **Devices** tab lists the devices that joined, who they belong to, their addresses and whether they are online. A device that offers to route a network, such as one at home started with `tailscale up --advertise-routes=192.168.1.0/24`, routes it for the others once you approve it. Making and expiring keys, approving routes and removing devices are Headscale's own and go to the audit log rather than through change sets.

## Wake-on-LAN

A machine to wake is its network card's hardware address, with the SecureOn password the card wants, if any. **Wake up** sends it the magic packet three times on the network it's on, to the broadcast address or the one you give, on UDP port 9 unless set. The SecureOn password is kept with the panel's secrets and never shows in a change set or a log.

## Dynamic DNS

A dynamic DNS name keeps pointing at the address the internet sees this server at. Every few minutes, five unless set, Racksail asks an address echo service, icanhazip.com or ipify, for the server's IPv4 address, its IPv6 address or both, and points the name at it when it changed. **Check now** checks at once. Racksail asks the echo services only for the names you keep current: until there is one, the overview finds the address the internet sees when you ask it to.

Where the name is kept:

- **A zone this server serves**, through the DNS module, which keeps the name's records as it keeps the zone's others. Without the DNS module, or without a zone the name is in, the name's **Address** tab lists the records to make by hand where its zone is hosted, until the name can be kept here.
- **An outside DNS provider** an add-on brings, such as a registrar's or a CDN's, with the settings and API token its form asks for. The add-ons installed list their providers when you add the name.

A connection behind the carrier's own NAT, which shares one address among the provider's customers, can't be reached at the address the echo service sees. Racksail notices from the address's range and says so in the inbox rather than pointing the name at it: ask your provider for a public address, or reach the server through the mesh network.

## Hardware sensors

Setting the sensors up installs lm-sensors and reads the chips every minute, or as often as you choose. **Monitoring → Sensors** shows every temperature, fan, voltage, current and power reading by chip, with the limits the chips report. Alerts of your own raise an inbox item and an event when a reading goes above or below a value you set, such as a CPU above 80 °C or a fan below 300 RPM, and clear when it's back. Virtual machines rarely have chips to read.

**Settings → Hardware sensors** sets the sensors up, how often they're read and your alerts: choose one of the sensors read now, give a limit above, below or both, and save, after a preview of the change.

## Apps behind sign-in

**Marketplace → App sign-in** lists the apps you sign in to both ways: those behind the panel's sign-in and those that sign in with Racksail, each with what sets a new one up.

An app on this server or your network, such as Home Assistant at `192.168.1.20:8123`, can be published through the edge with the panel's sign-in in front, at a host name of yours or, without one, at the temporary name or [port of the server](../containers/#without-a-host-name) it gets. Only the people it's given to get through: everyone whose role reaches the whole server, and those given the app with a grant on it that has the permission `home.sso_app.use`. An app's **Who may use it** tab lists them, and **Give access** or **Take away** there changes someone's user to match, after a preview of the change, asking you to confirm it's you as changes of users do. Paths you list skip the sign-in, such as `/api` for an app whose phone app signs in with tokens of its own.

## Apps that sign in with Racksail

Apps that speak OpenID Connect, such as Nextcloud, Grafana or Immich, can sign people in with their Racksail user. Add the app with the address it takes people back to, as its documentation gives it; its **Set up the app** tab has what the app is set up with: the issuer, `https://<the panel's host name>/api/v1/home/oidc`, the client ID and the endpoints for the apps that ask for each. An app that keeps a secret gets the one you give, of at least 32 characters, such as a random one `openssl rand -hex 32` makes; one that runs where it can't keep a secret, such as a phone app, proves itself with PKCE instead.

Apps get the person's username, name and email address as they ask, and with the `groups` scope their roles on the server and on the app. Only the people the app is given to sign in to it, as for apps behind sign-in, with the permission `home.oidc_client.use`; an add-on's hook can refuse others. Tokens last an hour; apps sign people in again after that, which takes no input while their panel session lasts.

An app can ask for more. One that asks to sign you in without showing anything gets you back at once while you're signed in to the panel, and hears that you need to sign in otherwise. One that asks you to sign in again, or to have signed in within a time it gives, as some do before a sensitive step, gets you to confirm it's you, with your password, an authenticator code or a passkey, when you signed in to the panel longer ago; **Back to the app** goes back without, and the app hears you didn't. Apps learn when you last proved who you are, and how you signed in to the panel: with a password, a passkey, a code, or two of these. An app that names who it expects, from a sign-in it had before, signs in nobody else.

A sign-in finishes in the browser it started in: the app sends the browser to the panel, which remembers it with a cookie of its own, and only that browser goes back to the app signed in. Someone who opens a link to a sign-in another person started is told to start it again from the app, so nobody can be signed in to an app as you with a link. An app has five minutes to trade the code it gets for tokens.

Other modules use the same provider for the apps they run, through the `home.sso` capability. The secret an app's client is made with is kept with the panel's secrets from the moment its change is planned, and removed once the client has been gone for a month, too long for undoing the change that removed it to bring it back, or never came, as for a change that was only previewed.

## For other modules and add-ons

| Capability | What it gives |
|---|---|
| `home.vpn` | The VPN's and the mesh network's networks, so a service can let in only the devices on them |
| `home.ups` | Whether the server runs on battery, the battery's charge and runtime, and when it shuts down |
| `home.sso` | OpenID Connect clients for the apps a module runs, made and released with them |

Add-ons can hear every UPS event at `home.ups.event`, the address changes of dynamic DNS names at `home.dynamic_dns.address_changed`, and decide who signs in to an app at `home.oidc.sign_in`.

Their system hooks can also patch the configuration the module writes, which shows in the preview with their name beside it: Headscale's at `system.headscale.config`, such as the devices' domain, their resolvers, the addresses they get, which `home.vpn` then reports, and how long they stay signed in, and NUT's at `system.nut.config`, such as how long after a power cut the server shuts down. Headscale's host and its own relay stay as you set them, NUT's patches never see a password, and a patch Headscale or NUT couldn't read is left out.

## Backups and monitoring

Backups keep each VPN's server key and the peers' preshared keys, and Headscale's database, stopped for a moment while it's copied, beside the module's settings. Monitoring watches NUT, every VPN and Headscale, with metrics such as `racksail_home_ups_battery_charge_percent`, `racksail_home_vpn_peers_connected`, `racksail_home_mesh_nodes_online` and `racksail_home_sensor_temperature_celsius`.

## Ports

Nothing is opened just because the module is on. Each port opens in the firewall with the change that needs it, shows in that change's preview, and closes again with what opened it.

| Port | What | When |
|---|---|---|
| 51820/udp | WireGuard | Each VPN's own port, 51820 unless set, from the networks its peers may connect from, while the VPN exists |
| 3493/tcp | Network UPS Tools | Only while a UPS is shared, from the networks of the machines watching it |
| 3478/udp | STUN | Only while the mesh network runs its own relay |

Headscale and the apps behind sign-in are served through the edge's own HTTPS port.
