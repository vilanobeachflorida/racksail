---
title: "Multi-server"
description: "Joins other servers to the panel, places accounts by the room each has, moves accounts between servers while they run, keeps warm standbys that take over, and keeps a standby panel."
---

The Multi-server module joins other servers to one panel. Each server runs Racksail's agent and keeps a few connections open to the panel, so it needs no open management port; the panel reaches it over those connections and runs everything that is placed there through its agent. Find it under **Multi-server** in the panel: **Servers**, **Placement**, **Moves** and **Standby**. The home screen has a card that says how many servers answer and what waits for you, and every account's screen has a **Server** tab.

Nothing is installed when you turn the module on. The panel listens for servers on port 8444, the hub, only while the cluster has servers or one is waiting to join. A standby panel installs [Litestream](https://litestream.io/) when you set one up.

## Adding a server

1. Install Racksail on the new server, as you did on this one.
2. Under **Multi-server → Servers**, choose **Add a server**. Give it a name, such as `web2`, the address the other servers reach it at, such as its address on a private network, its roles and any labels.
3. Check the preview of the change and apply it. The panel then shows a command once, with a one-time join token in it. Run it as root on the new server:

   ```sh
   sudo racksail agent join panel.example.net 3f9c... --fingerprint 8a1d...
   ```

4. Restart the agent there, `systemctl restart racksail-agent`, and the server shows as **Online** within a minute.

Once a server joins, this panel drives its agent. The new server's own panel still answers at its address, but leave it unused: it has admins, settings and an audit log of its own, which don't see what the cluster does there, and what it would change acts on the same agent. Anything it publishes on that server's edge is taken off again within a minute, since the cluster keeps the edge to what it places there. Sign in to this panel to manage the server.

The command checks the panel's certificate authority against the fingerprint before it hands over the token, so nothing pretending to be the panel can take it. The token works once and for 24 hours unless you choose up to 168; only its hash is kept, and it is gone once the server joins. A server that didn't join in time gets **New join token** on its screen, previewed like any change, and the old token stops working once the new one is applied. Each address may try to join ten times a minute, and a join that the panel's certificate authority couldn't sign is refused before the token is spent. The new server trades the token for a certificate from the panel's own certificate authority, and from then on its agent and the panel check each other's certificates on every connection: mutual TLS, with the server's identity in its certificate rather than its host name. The panel renews the hub's own certificate before it runs out.

When the new server's address is on a private network and so is the panel's, the command joins at the panel's private address, so the server connects from where the panel's firewall lets it in. Otherwise it joins at the panel's public name.

Join tokens are made only by **Add a server** and **New join token**, which need the permission to add servers to the cluster; editing a server can't set one.

### Firewalls

With the Network module, the panel's firewall lets each server reach the hub on port 8444, and Incus's port 8446 for virtual machines moving off the panel's server, from that server's address only. While a server's address is left out, the hub's port is open to every address, where joining still needs the token and connecting a certificate; give every server its address to close it to the rest.

The joined servers let each other reach Incus's port 8446, for virtual machines moving between them, and DNS on port 53, which tells a DNS secondary that a zone changed, and nothing else: each joined server's firewall keeps the addresses of the panel's server and of every other joined server in a cluster list of its own, apart from its allow list, and that list opens only the cluster's ports. Moves, standby copies and the standby panel's replica go through the servers' agents, which the panel reaches over their mutual TLS connections, so they need no other port. Your own allow list stays as you keep it. A server's addresses come out of the others' cluster lists once it is removed, and a server being removed empties its own while its agent still answers.

A database server that sites on other servers use has its port opened to those servers alone, in the firewall of the server it runs on, the panel's own included: each server keeps a second cluster list of addresses and ports, which the panel fills from where the databases' accounts run, and empties of what no longer connects, as soon as a database server, its databases and users, or the sites and apps that use them change or move to another server, and again every minute. On a joined server, the networks a database server's users may connect from go into that list too, since the Network module keeps the panel's own firewall alone. Applying the firewall again keeps both lists, and they are saved with the ruleset that loads at boot.

The module can't be turned off while the cluster has servers. Removing it with its data removes every server that way.

### Removing a server

Removing a server cuts its agent off at once. A server that still has anything placed on it, accounts, virtual machines or any other resource, can't be removed; move those that can move first, or remove them. Nor can the server that keeps the standby panel, or one an unfinished move goes from or to. A standby pair whose server was removed neither copies nor fails over any more, and says so until it is removed.

## Roles and labels

Roles say what a server is for: **web**, **databases**, **DNS**, **storage** and **virtual machines**. New accounts go only to servers with the web role. Mail and backups always run on the panel's own server, so they have no role. Labels are names and values you choose, such as `region=eu` or `disk=ssd`, which the placement settings can ask for.

**Drain** keeps anything new off a server while what runs there keeps running, as before maintenance or before removing it. **Most accounts** caps how many accounts go on one server.

### DNS secondaries

With the DNS module on, every server with the DNS role keeps a secondary of every zone the panel serves. The secondary copies the zones from the panel's server by zone transfer, which only that server's addresses may make, and follows each change. Taking the role away, or removing the server, removes its secondaries. List the servers with the DNS role as your domains' name servers to keep them answering while one server is down.

## Health and capacity

**Multi-server → Servers** lists every server with whether its agent is connected, the Racksail release it runs, how many accounts it has, and the share of its memory and disk still free. A server's own screen adds its host name, processor, load and when the panel last read it. The panel reads every server each minute; **Check now** reads one at once. The servers list, the hub's state and the placement ranking update by themselves while you look at them.

Monitoring records whether each server answers and how much room it has (`racksail_cluster_server_up`, `racksail_cluster_server_accounts`, `racksail_cluster_server_memory_available_ratio` and `racksail_cluster_server_disk_free_ratio`), and how long ago each standby pair's last copy and the standby panel's replica reached their standby (`racksail_cluster_standby_copy_age_seconds` and `racksail_cluster_panel_standby_replica_age_seconds`). The panel's health report says when the hub isn't running or a joined server doesn't answer, when the standby panel's replica hasn't arrived for ten minutes or Litestream hasn't run on the panel's server for a minute, when a standby pair that isn't paused hasn't copied for three of its intervals, when a pair's standby serves its primary's accounts while the primary answers, with why what the primary ran for them couldn't be frozen there if it couldn't, and when a pair doesn't fail over on its own since its standby still reaches the websites of the primary the panel lost, or couldn't tell whether it does. The timeline records servers joining, going offline, answering again and being upgraded, and each move and standby copy, failover and failback.

## Placement

**Multi-server → Placement** shows where the next account goes and every server ranked for it, with why the others can't take one. When none can, it says which server comes closest and what keeps it from taking one. A server is passed over while it is drained, doesn't answer, lacks the role or a label the settings ask for, has as many accounts as it may, or has less free memory or disk than the settings keep in reserve, 10% and 15% unless you change them. Its release must also be the panel's or one minor release behind.

The placement settings, under **Settings → Placement** or **Placement settings** on the placement screen, choose how accounts are spread:

- **Balanced** puts each new account on the server with the most room left.
- **Packed** fills one server before the next, keeping others free for large accounts.

The panel's own server takes no accounts unless the settings let it, as on a small cluster, except the accounts a [migration](../migration/) brings, which start there, where it puts their data, and move from there. Placing something on a server by hand is held to the same rules. What an account owns, such as its sites and apps, what it installs from the [marketplace](../marketplace/) and its SFTP users, goes on the account's server, as does its hosting, and so do its own database servers, dedicated ones and its sites' caches, which run as the account beside its files. A new shared database server goes on a server with the databases role, and a database goes on its database server's. Anything placed on a server reconciles through that server's agent from then on, and the file manager and the terminal open an account's files on the server it runs on.

Some of what the panel offers runs on its own server alone, so an account on another server goes without it while the module behind it is on: the malware scans of [Security scanning](../security/#on-a-cluster), whose ClamAV reads only the panel's server, so its files are scanned with the web-shell rules alone; [Adminer](../databases/), which doesn't open the databases of a database server on another server; runtimes from the [builder](../builder/), so its sites run on stock runtimes; and the local mail command of the [Mail](../mail/) module, so its sites and scripts send their mail over SMTP, signed in as one of its mailboxes. The placement screen, a server's screen, an account's **Server** tab and the form that moves an account say which of them apply, and the placement ranking lists them under `panelOnly` for scripts and the assistant.

### Databases on another server

A site or an app uses the shared database server of the engine it asks for wherever that runs, preferring one on its own server. On another server, it connects to that server's address over TLS, as the Databases module asks of clients on other machines: the database server listens on every address and takes them over TLS alone, its user may connect from the address of the site's server and nowhere else, over TLS on MySQL-family servers and by a `hostssl` rule on PostgreSQL, and the site gets the address and port with `DB_SSLMODE=require`, which `DATABASE_URL` carries as `sslmode=require` for PostgreSQL. Once the account runs beside its database server again, after a move or a failover, its sites connect on the socket, and the user and the port close to the other server.

Each server's own web server, its edge, serves the websites and published apps that run there, since a site's PHP or an app's port is on its own server, which only that server's edge reaches. The panel sets the routes of a joined server's edge through its agent, which starts the edge the first time it has something to serve and has it start at boot from then on, and answers the questions that edge asks, such as whether a name may have a certificate, as it does for its own. A joined server that serves sites needs ports 80 and 443 open to visitors, as the panel's own does. Their records point there too: the DNS records of an account's sites and of the apps it publishes, those a site's **Domains** tab lists among them, and with the DNS module the default records of the account's new zones point at its server's public addresses, or at its address when it has none, and a site's domain is verified once it points there. An app published behind the panel's sign-in runs only on the panel's own server, whose edge can ask the panel about each request; publish it for everyone if it has a sign-in of its own.

## Moving an account

A move takes an account to another server while it keeps running. Start one from the account's **Server** tab, which says where the account runs, or from **Multi-server → Moves → Move an account**:

1. Choose the account and the server it goes to, which must have joined, run the panel's release and have the web role. The panel's own server is offered too. An account with an app published behind the panel's sign-in moves only to the panel's own server, as does one with a site whose runtime comes from the [builder](../builder/), and one with a database server of its own doesn't move, since a running server's data can't be copied as files are: move its databases to a shared server first.
2. Choose how short its DNS records are kept while it moves, 300 seconds unless you change it, from 30 to 3600, and whether the cutover waits for you.
3. Check the preview and apply it.

The move then copies the account's files to the new server and with the DNS module keeps the TTLs of the account's records short, so resolvers soon learn the new address. Nothing changes for the account's visitors yet. **Copy again** copies the files once more, as often as you like. Directories that are Btrfs subvolumes of their own, as the files of an account with a disk quota are, go as snapshots: after the first copy, each sends only what changed since the one before, so copying again shortly before the cutover keeps the cutover short. Other directories go as archives, whole each time.

**Cut over** makes a last copy, runs the account and everything it owns on the new server, its sites' caches among them, whose edge serves its websites and published apps from then on, puts the files in place there and points the account's records that held the old server's addresses at the new server's, giving back their TTLs. Records the panel doesn't serve, such as those of a domain whose zone is elsewhere, or every record without the DNS module, are yours to point at the new server. Records follow a server's public addresses to the new server's public ones, and private to private; give a server its public addresses with **Edit** on its screen for its records to follow it. With a standby pair that fails over by moving an address, they follow the address too: an account moving onto the pair's primary has its records point at the address, and one moving off the primary, or off the standby that took it over, has them point away from it. A move set to cut over by itself does this as soon as the first copy is done.

With the [Hosting](../hosting/) module, an account's hosting goes along: its plan's disk quota and any slowdown apply on the server it runs on, a suspended account's slice is frozen there and the suspension page goes in front of its sites on that server's edge, and its disk, memory and CPU use and the domains its sites answer on are read there.

Once nobody reaches the old server any more, **Finish** removes the account's old copy from it, takes its sites and apps off the old server's edge and removes the copies the move kept on the new one. Until then the old copy is still there, and the old server's edge still serves it to whoever has the old addresses.

A move that fails says why on its row and can be copied again or cut over again, as can one the panel stopped in the middle of when it restarted. An account moves one move at a time, and a move can't take an account to the server it is on, nor start while a standby pair of the server the account is on, or of the one it would go to, fails over or fails back, or waits for a failback that stopped half way to be tried again.

## Standby and failover

A standby pair keeps a warm copy of a server on another, to run its accounts there if it fails. Both servers need their data, under `/srv/racksail`, on Btrfs.

Under **Multi-server → Standby**, choose **Add a standby pair**: its name, the server copied, which may be the panel's own, the standby that keeps the copies, how often a copy is made, every 15 minutes unless you choose from 5 minutes to a day, and how many copies the standby keeps, 3 unless you choose up to 30. Each copy dumps the server's databases, takes read-only snapshots of its data subvolumes and sends them to the standby with Btrfs send and receive, only what changed since the last copy. **Copy now** makes one at once. A server is in one pair at most, either side.

The pair also says how visitors reach the standby once it takes over:

- **Point the accounts' DNS records at the standby**, through the DNS module, as a move does; records the panel doesn't serve are yours to change, and while the DNS module is off, as the pair's card then says, all of them are. Meanwhile the pair keeps the TTLs of its accounts' records at 300 seconds at most, looking again every 10 minutes, so resolvers soon learn the standby's addresses once it takes over, and the server's again once it fails back. Removing the pair gives the records back their own TTLs, but not those of an account whose move keeps them short until it cuts over.
- **Move a failover address to the standby**, through the Network module's failover addresses and the provider that routes the address. While the primary's accounts run on a server other than the panel's own, on the primary or on the standby once a failover ran them there, the records of their sites and of what they publish point at the address rather than at that server's own addresses, so they follow it there and back. The standby's own accounts keep the standby's addresses.

**Fail over** runs the server's accounts and database servers on the standby from the last copy: it puts the copy's files in place, loads the databases' dumps and sends the traffic there, where the standby's edge serves the accounts' websites and published apps. A server that still answers stops serving them, since what visitors changed there would be lost when the pair fails back, and what it ran for the accounts is frozen there, as a suspension does: their sites, scheduled jobs and workers and their own database servers, which run in each account's slice, keep still rather than act on what the server had then, such as by sending mail twice. A server that didn't answer has them frozen once it does, within a minute, and so does one that answers again after a restart, which thaws them. If freezing them fails, the pair's card and the health report say why. What changed on the server after the last copy isn't on the standby, unless you tick **Copy first** for a failover you plan, such as to take the server down: it makes one last copy while the server still answers, so the standby misses only what changes during the failover. Leave it off when the server's data went bad, since the copy would bring that along. A failover tried again after one that stopped half way can't copy first, since it runs accounts on the standby already. Tick **Fail over on its own when the server stops answering** to have the cluster do it once the server hasn't answered for 5 minutes, or the time you choose. First the standby tries the server's websites, on ports 443 and 80 of its public addresses, or of its address when it has none: while it reaches them, the server still serves its visitors and only the panel lost it, so the pair doesn't fail over on its own, which would leave both servers running the accounts, and its card says so. Nor does it while the standby can't tell, as when the call to it fails or it runs a release without the check: the card and the health report say why. Nor does it while the panel doesn't reach the standby either, as when the panel itself lost the network. If such a failover fails before it runs anything on the standby, the pair tries again once the same time has gone by.

**Fail back**, once the server answers again, dumps the databases on the standby, copies the accounts' files back in place of what the server still had from before, thaws what the server ran for them, runs them on the server again with their databases, sends the traffic back and takes the accounts' sites and apps off the standby's edge. What the accounts gained on the standby meanwhile goes back with them, such as a site added there or a database added on a database server that failed over; an account moved off the standby since stays where it runs, with what it has there, and one moved back to the server is thawed there before it runs there. Copies start again from then on.

A failover or failback that fails says why on the pair's card and can be tried again, as can one the panel stopped in the middle of when it restarted. Trying a failover again takes along what the first try already ran on the standby, and trying a failback again what the first try already ran on the server again. A failover that stopped after it ran any of the accounts on the standby stays failing over until it is tried again. A failback that stopped after it ran any of them on the server again stays failing back until it is tried again, and accounts don't move to or from either server meanwhile. Either one that failed before then leaves the pair as it was, with why on its card. While a pair has failed over, what the failover took to the standby, an account, its sites or a database, can't be deleted until the pair fails back: deleting it would remove it from the standby alone and leave the server's old copy, which runs again once the server restarts or the pair fails back. What the accounts gained on the standby meanwhile can be deleted, and while a failback that stopped half way waits to be tried again, nothing it takes back can. If the server is gone for good, remove the pair first. A pair can't be removed while it copies, fails over or fails back. Removing one that failed over leaves its accounts on the standby, and what the server ran for them frozen there until it restarts.

When the backups module is on, a pair can also name a backups destination, such as a repository the standby keeps, which every new backup policy then sends to as well.

## Standby panel

A standby panel keeps another server ready to become the panel if the panel's own server is lost. Under **Multi-server → Standby → Standby panel**, choose the server, check the preview and apply it. Racksail installs Litestream on the panel's server and on the standby, checked against the checksums Racksail pins. The panel runs Litestream beside it, as the panel's own user and within the panel's limits, since only that user may open the panel's database; it streams the database every second into a replica in the panel's state directory, `/var/lib/racksail/replica`, and stops and starts with the panel. Every minute the files Litestream added to the replica go to the standby, and those it deleted go from it, along with the panel's secrets, still encrypted. The key they are encrypted with goes there once, sealed for the standby as the credential `racksail-standby-secrets-key`, beside the key of the standby's own panel. The card says when the replica last arrived and whether the key is there, and warns when Litestream isn't running, since the replica then stops following the database. **Ship now** sends the replica at once rather than within the minute, as just before taking the panel's server down: promoted right after, the standby then misses only what changed in between.

Removing the standby panel, or choosing another server for it, takes the replica, the secrets and the key off the server that kept them, when that server answers.

If the panel's server is lost, run this as root on the standby:

```sh
sudo racksail agent promote --yes
```

It first checks that the replica, the secrets and the key are there, and changes nothing if one is missing. It then stops the standby's own panel and keeps its database, secrets and key file aside under names ending in `.before-promote-` and the time, and its key as the credential `racksail-secrets-key-before-promote-` and the time. It restores the panel's database from the replica, puts the panel's secrets and their key in place and starts the panel with them. If a step fails, the standby's own panel is put back as it was. Then point the panel's name at the standby's address, so people and the other servers' agents reach it there. The restored panel still lists the old standby panel, which names the server that is now the panel: it ships nothing there any more and says so. Remove it, or have it name another server, to have a standby panel again.

## Versions and upgrades

Each server's release is checked against the panel's. Upgrade the panel first, then the servers one at a time: a server one minor release behind the panel keeps working meanwhile, since the agent protocol only ever adds operations, though accounts move only to servers on the panel's release. A server further behind, of another major release or newer than the panel shows **Too far apart** or **Newer than the panel**; placement passes it over, and the panel makes no calls to it but the upgrade until it is upgraded.

**Upgrade** on a server's screen installs the panel's own release there; its preview lists the download, the snapshots and the restart on that server. The server's agent downloads the binary for its architecture, checks it against the release's signed manifest, takes snapshots of the system first and puts the old binary back by itself if the new one doesn't come back healthy. The panel waits up to five minutes for the agent to reconnect on the new release. A panel running a development build can't upgrade servers, since only a published release can be installed.

For a rolling upgrade, **Upgrade servers in turn** on the servers list upgrades every joined server that doesn't run the panel's release, in one change set: one server at a time, each back on the new release before the next starts, stopping at the first that doesn't come back.

## Backups

The module's own records, its servers, placement settings, moves, standby pairs and standby panel, are in the panel's database and so in its backups. The copies a move or a standby pair keeps on a server are made again from the server they copy, so there is no need to restore them. An account's archives and restores stay on the panel's own server, where backups make and run them, when the account moves.

## Limits

- Moves copy directories that aren't subvolumes of their own, such as the files of an account without a disk quota, in full each time.
- Standby pairs copy databases as dumps made with each copy, not as replicas that follow every change.
- A primary that answers again while its standby serves its accounts runs what it ran for them, on what it had then, until the pair freezes it within a minute, and starts again the shared database servers that failed over, which nothing the cluster runs uses there any more. The health report says so: fail back soon, since no copies of the accounts are made meanwhile.
- An automatic failover goes by what the panel and the standby reach. A primary that neither reaches but visitors still do keeps serving them, until the TTLs of the accounts' records run out when the pair fails over by DNS, and what changes there meanwhile is overwritten when the pair fails back; a pair that moves a failover address takes the address away from the primary. A primary whose websites take connections but serve nothing doesn't fail over on its own.
- An app published behind the panel's sign-in is served only while it runs on the panel's own server: a move to another server refuses its account, and a failover to another server leaves it unserved until it fails back.
- The [builder](../builder/) builds and keeps runtimes on the panel's own server alone. A site on another server runs on a stock runtime, which it installs there: one can't be given a runtime from the builder there, a move to another server refuses an account with one, and after a failover to another server such a site doesn't start until it fails back.
- The [Virtual machines](../vms/) module keeps its ISO library on the panel's own server, and the [Network](../network/) module makes the bridges of machines' network cards there alone. A machine with ISO images in its CD drives or with network cards runs there: placement keeps it there whichever servers have the vms role, one can't be put on another server or be given them there, and one with network cards doesn't move to another server.
- The [Mail](../mail/) module runs on the panel's own server, and so does the local mail command its sites and scripts send with: a site on another server sends its mail over SMTP, signed in as one of its account's mailboxes.
- A move leaves an account's databases on their shared servers, which its sites then reach over the network, and refuses an account with a database server of its own.
- A database on a database server that runs on another server of the cluster can't be opened in Adminer, which runs on the panel's own server, nor copied to a database server on a different server, and it imports and exports files of its account only while the account runs on the same server.
- Sites and apps reach a database server on another server over TLS alone. WordPress and WooCommerce sites from the catalog ask for it, but PHP's MySQL clients ask for TLS only when told to, WordPress with `MYSQL_CLIENT_FLAGS` set to `MYSQLI_CLIENT_SSL`, PDO with its SSL options, so keep the shared MySQL-family server of other PHP sites that don't on the servers they run on.
- The Network module keeps the firewall of the panel's own server alone. A port opened for something that runs on another server, such as one an account's app publishes or a virtual machine forwards, is opened on the panel's own server rather than on the one it runs on, so open it in that server's own firewall. The cluster opens only its own ports there, and those of the database servers that sites on other servers use.
- [Backups](../backups/#on-a-cluster) run on the panel's own server and reach only what is there. What an account runs on another server, and the databases of a database server there, are left out of backups, snapshot schedules, replications and archives, and restores and imports of them are refused. A backup that leaves something out ends partial and names it.
- [Security scanning](../security/#on-a-cluster) runs ClamAV on the panel's own server alone, so its scans read the files of accounts on other servers with the web-shell rules alone.
- Turning a module off, or removing it, stops and uninstalls what it runs on the panel's own server alone: what it runs on another server, such as an account's apps or a database server there, keeps running there, and what it installed there stays.
- A standby panel is up to a minute behind the panel: what changed after the replica last arrived isn't there once the standby is promoted.
- A promoted standby sets up again what ran on the lost panel's own server, its accounts and the rest, as the panel's database describes them, but without their files or the contents of their databases: bring those back from backups.

Virtual machines move between servers with the [Virtual machines](../vms/) module.
