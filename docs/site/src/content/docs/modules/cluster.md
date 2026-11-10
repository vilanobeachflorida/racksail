---
title: "Multi-server"
description: "Joins other servers to the panel, gives them roles and labels, places new accounts by the room each has, and checks their release against the panel's."
---

The Multi-server module joins other servers to one panel. Each server runs Racksail's agent and keeps a few connections open to the panel, so it needs no open management port; the panel reaches it over those connections and runs everything that is placed there through its agent. Find it under **Multi-server** in the panel.

Nothing is installed when you turn the module on. The panel listens for servers on port 8444, the hub, only while the cluster has servers or one is waiting to join.

## Adding a server

1. Install Racksail on the new server, as you did on this one.
2. Under **Multi-server → Servers**, choose **Add a server**. Give it a name, such as `web2`, the address the other servers reach it at, such as its address on a private network, its roles and any labels.
3. Check the preview of the change and apply it. The panel then shows a command once, with a one-time join token in it. Run it as root on the new server:

   ```sh
   sudo racksail agent join panel.example.net 3f9c... --fingerprint 8a1d...
   ```

4. Restart the agent there, `systemctl restart racksail-agent`, and the server shows as **Online** within a minute.

The command checks the panel's certificate authority against the fingerprint before it hands over the token, so nothing pretending to be the panel can take it. The token works once and for 24 hours unless you choose up to 168; only its hash is kept, and it is gone once the server joins. A server that didn't join in time gets **New join token** on its screen, previewed like any change. Each address may try to join ten times a minute, and a join that the panel's certificate authority couldn't sign is refused before the token is spent. The new server trades the token for a certificate from the panel's own certificate authority, and from then on its agent and the panel check each other's certificates on every connection: mutual TLS, with the server's identity in its certificate rather than its host name.

With the Network module, the panel's firewall lets each server reach the hub on port 8444, and Incus's port 8446 for virtual machines moving off the panel's server, from that server's address only. While a server's address is left out, the hub's port is open to every address, where joining still needs the token and connecting a certificate; give every server its address to close it to the rest. The joined servers' own firewalls aren't opened to each other yet, so open port 8446 between them yourself to move virtual machines from one joined server to another.

Removing a server cuts its agent off at once. A server that still has anything placed on it, accounts, virtual machines or any other resource, can't be removed; remove them or move those that can move first.

Join tokens are made only by **Add a server** and **New join token**, which need the permission to add servers to the cluster; editing a server can't set one.

## Roles and labels

Roles say what a server is for: **web**, **databases**, **mail**, **DNS**, **storage**, **virtual machines** and **backups**. New accounts go only to servers with the web role. Labels are names and values you choose, such as `region=eu` or `disk=ssd`, which the placement settings can ask for.

**Drain** keeps anything new off a server while what runs there keeps running, as before maintenance or before removing it. **Most accounts** caps how many accounts go on one server.

## Health and capacity

**Multi-server → Servers** lists every server with whether its agent is connected, the Racksail release it runs, how many accounts it has, and the share of its memory and disk still free. A server's own screen adds its host name, processor, load and when the panel last read it. The panel reads every server each minute; **Check now** reads one at once.

Monitoring records whether each server answers and how much room it has (`racksail_cluster_server_up`, `racksail_cluster_server_accounts`, `racksail_cluster_server_memory_available_ratio` and `racksail_cluster_server_disk_free_ratio`), and the panel's health report says when the hub isn't running or a joined server doesn't answer. The timeline records servers joining, going offline, answering again and being upgraded.

## Placement

**Multi-server → Placement** shows where the next account goes and every server ranked for it, with why the others can't take one. A server is passed over while it is drained, doesn't answer, lacks the role or a label the settings ask for, has as many accounts as it may, or has less free memory or disk than the settings keep in reserve, 10% and 15% unless you change them. Its release must also be the panel's or one minor release behind.

**Placement settings** choose how accounts are spread:

- **Balanced** puts each new account on the server with the most room left.
- **Packed** fills one server before the next, keeping others free for large accounts.

The panel's own server takes no accounts unless the settings let it, as on a small cluster. Placing something on a server by hand is held to the same rules, and anything placed on a server reconciles through that server's agent from then on.

## Versions and upgrades

Each server's release is checked against the panel's. Upgrade the panel first, then the servers one at a time: a server one minor release behind the panel keeps working meanwhile, since the agent protocol only ever adds operations. A server further behind, of another major release or newer than the panel shows **Too far apart** or **Newer than the panel**, and placement passes it over until it is upgraded.

**Upgrade** on a server's screen installs the panel's own release there: the server's agent downloads the binary for its architecture, checks it against the release's signed manifest, takes snapshots of the system first and puts the old binary back by itself if the new one doesn't come back healthy. The panel waits up to five minutes for the agent to reconnect on the new release. A panel running a development build can't upgrade servers, since only a published release can be installed.

For a rolling upgrade, **Upgrade servers in turn** on the servers list upgrades every joined server that doesn't run the panel's release, in one change set: one server at a time, each back on the new release before the next starts, stopping at the first that doesn't come back.

## What it doesn't do yet

Moving accounts between servers, warm standby pairs with failover and failback, a standby panel and DNS secondaries on every DNS server are planned for this module and not available yet. Virtual machines already move between servers with the [Virtual machines](../vms/) module.
