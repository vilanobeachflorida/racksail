---
title: "Databases"
description: "Database servers by engine and version, databases, users, grants, remote access, slow queries and Adminer."
---

The Databases module runs database servers and keeps the databases and users on them: MariaDB, MySQL, Percona Server and PostgreSQL for data, Valkey and Memcached for caches. Every server runs one engine at one version, so a server can stay on MySQL 8.0 for an old app while another runs PostgreSQL 18. Find it under **Databases** in the sidebar: the overview shows the servers, what needs attention, the engines and Adminer, and **Database servers**, **All databases** and **Database users** list each.

Nothing is installed until it's needed. The first server of an engine and version installs its software; a site whose app asks for a database gets one on the right server, made first if there is none.

## Engines

| Engine | Versions | Where it comes from |
|---|---|---|
| MariaDB | 11.8 | Debian |
| MariaDB | 11.4, 10.11 | MariaDB's archives, checked against the checksum Racksail pins for each, as MariaDB published it; amd64 servers only |
| MySQL | 8.4, 8.0 | Oracle's archives, checked against their signature |
| Percona Server | 8.4, 8.0 | Percona's archives, checked against the checksum Racksail pins for each, as Percona published it; amd64 servers only |
| PostgreSQL | 18, 17, 16, 15, 14 | The PostgreSQL project's repository for Debian |
| Valkey | 8.1 | Debian |
| Memcached | 1.6 | Debian |

The overview lists the engines with their versions, which of them run on this server already, and those that run on some machines only. A version its vendor builds nothing of for your server's architecture, such as Percona Server or MariaDB 10.11 on an arm64 server, is refused before anything is downloaded: the preview of a new server says so, and so does the check on the **Switch engine** tab.

MariaDB, MySQL and Percona Server speak the same protocol and make one family: databases and users move between them, and a server can switch from one to another. PostgreSQL is a family of its own. Valkey and Memcached keep no databases or users; apps use them as caches.

The keys vendors sign their software with are pinned in Racksail by their fingerprints and fetched from the vendors the first time they're needed; a key with another fingerprint is refused, and nothing it signed is installed. A kept key is checked against its pin again each time it's used, so one put in its place later is refused too, and fetched from the vendor again, as is one the vendor has renewed since. Vendors let their keys expire, or renew them, and go on publishing what they signed with them, so a release signed before its key expired still installs. The PostgreSQL repository is limited to PostgreSQL and its client library, so it can't replace anything else on the server.

New releases of the versions from a vendor's archive, such as MySQL 8.4.14 after 8.4.13, come with Racksail's updates, after they worked on a test server. Racksail installs them beside the one in use. A server that is running stays on its release until it restarts, so restart it when that suits its apps.

Versions that come from a vendor's archive are unpacked under `/opt/racksail/runtimes`, each release in a directory of its own, and run side by side with the rest. They need a few of Debian's libraries, libaio, liburing, libnuma and ncurses, which the first such server installs; Debian 13 renamed libaio, so Racksail gives these builds a link under the name they ask for, in a directory of their own rather than among the system's libraries. MariaDB's versions from its archives are run with their own server and administered with Debian's MariaDB client, which speaks to every version.

## Servers

A server is **shared** or **dedicated**. A shared server belongs to the whole machine and runs as a system user of its own; every account's databases can go on it, with names that start with the account's name and an underscore, such as `acme_shop`. A dedicated server belongs to one account, runs as that account's user inside its sandbox and slice, and counts towards its limits.

Each server is a systemd unit, `racksail-db-<name>.service`, sandboxed to its own files: its configuration in `/etc/racksail/databases/<name>`, its data, logs and dumps in `/var/lib/racksail-db/<name>`, and its socket in `/run/racksail-db/<name>`. Clients on the machine connect over the socket or on `localhost` at the server's port, which is the engine's usual one for its first server and the next free one after that. A server of an account's own takes a port from 20000 to 29999, such as 23306 for MySQL or 25432 for PostgreSQL, so it never holds a port another service needs when the machine starts, and no server takes Racksail's own ports, 8443 and 8444. A cache dedicated to a site has no port at all, only its socket, which only the site's account can reach.

What a server's settings choose:

- **Memory** for its caches and buffers, which sizes the engine's own settings, such as InnoDB's buffer pool or PostgreSQL's shared buffers.
- **Clients at once**, the most connections it takes.
- **Slow queries**: what counts as slow, one second unless set, or none at all.
- **Engine settings** from each engine's list of settings that are safe to change, such as `max_allowed_packet` or `work_mem`. Settings that would let clients reach the server's files, such as `local_infile`, aren't on it.
- **Remote access**, below.
- For Valkey, what it keeps on disk (nothing, snapshots or a log of every write) and what it drops when its memory is full, and the **password** its clients sign in with.

MySQL and Percona Server keep no binary log, which nothing here reads, so each change is written once and a site's own user may create triggers and functions, and Percona Server's telemetry is off.

A server's **Connect** tab says where it listens, its socket and its port, and how its clients sign in. **Restart** stops and starts a server. Deleting a server deletes its databases and users with it, as its preview lists; undoing the delete brings them all back.

### Servers from the catalog

With the marketplace module on, its **Services** have an item for every engine version in the table above, such as **MariaDB 11.8**, **PostgreSQL 17** or **Valkey 8.1**. Installing one makes a shared server of that engine and version, as **Add a server** would, and installs the version's software first when no server runs it yet. The item asks for the server's name, its memory, whether new databases of its family that name no server go to it, and for Valkey what it keeps on disk; everything else is set on the server afterwards, as on any other. Installing an item needs this module on, and a version its vendor builds for amd64 alone, such as Percona Server's, installs on amd64 servers only.

- An item stays on its version. When the catalog changes an item without changing its version, such as its description, it offers a new revision of the item, which the marketplace lists as an upgrade. Upgrading brings that revision of its recipe and leaves the server's version and what it holds as they are, so it takes no snapshot; the databases are kept by their own dumps, in [backups](#backups).
- Uninstalling the item keeps the server, with what it holds, until you delete the server itself. A Memcached server keeps everything in memory, so it goes with its item.
- To move databases to a newer version, install that version's item, or make a server of it, and copy them there from their **Connect** tab; a PostgreSQL server can instead [switch to a newer version](#switching-engines) itself.

Each item names the day its version's end of life comes, as MariaDB, MySQL, PostgreSQL and Valkey publish them: Percona Server's versions end with the MySQL versions they build on, Valkey's day is the last of its security fixes, and the versions that are Debian 13's packages, MariaDB 11.8 and Valkey 8.1, follow their upstream's fixes. Once the day has passed, the item's summary says so too, and the item stays in the catalog for the databases, or the sites, that can't leave the version yet. Memcached publishes no end of life for its versions, so its item names none.

### Caches and who reaches them

A cache dedicated to an account listens on its socket alone, which only the account's own processes can open, so it needs no password. Anything else every process on the machine could reach, so:

- A Valkey server that is shared, or that listens on a port, always makes its clients sign in. Racksail makes a strong password for it, which apps given the cache through Racksail get; to connect apps of your own, set its **password** in the server's settings. Its preview and its history show that the password changed, never the password itself.
- Memcached runs without a sign-in. It has two, SASL over its binary protocol and an authentication file over its text protocol, but few of the clients sites use speak either, so Racksail leaves them off. A Memcached server of an account's own has no port, only its socket, and a site or an app of the server's own that asks for a Memcached cache is told to use Valkey instead. A shared Memcached server you make yourself is open to every account on the machine, so keep nothing private in it.

Caches don't take clients from other machines; only SQL servers do, for the networks their users connect from.

### Remote access

A server listens on this machine alone until **Take clients from other machines** is on. Even then, the firewall only lets in the networks the server's users may connect from: giving a user remote hosts, such as `203.0.113.7` or `10.0.0.0/8`, opens the server's port to them, and taking them away closes it again. MySQL-family servers take IPv6 addresses one at a time, not whole networks.

A server taking clients from other machines accepts them over TLS alone, so what they send never crosses the network in the clear: PostgreSQL's rules for them ask for it, and on MySQL-family servers each user's remote hosts require it, while clients on this machine connect as before. Racksail makes the server a certificate of its own, named for this machine and kept in `/etc/racksail/databases/<server>/tls.crt`; clients that check certificates, with PostgreSQL's `sslmode=verify-full` or MySQL's `--ssl-mode=VERIFY_IDENTITY`, need that file as their root certificate.

On a server of a [multi-server](../cluster/) installation, a shared server that sites and apps on other servers use takes them the same way without the setting: it listens on every address with TLS, their users may connect from those servers' addresses alone, and the cluster opens its port to those servers alone. A database server that runs on another server of the cluster is measured, has its slow queries read and keeps its dumps there, but Adminer, which runs on the panel's own server, doesn't open its databases. A database is copied between database servers on the same server of the cluster, and imports and exports reach the account's files only while the account runs on the same server as the database's server; the database's dumps stay beside it either way.

### Replicas

On a [multi-server](../cluster/#standby-and-failover) installation, a standby pair has each MariaDB and PostgreSQL server of the server it copies keep a replica on its standby, which follows every change the server makes: a MariaDB replica by GTID replication from the server's binary log, a PostgreSQL one by streaming replication from a replication slot the server keeps for it. The replica runs under the server's own name there, with its unit, its directories and its settings, as the system user `racksail-db-<server>` even for an account's own server, so once it takes over the server runs on from its data, as the account where it runs as one. It signs in to its server over TLS as `racksail_replica`, a user that may only replicate and only from the replica's server, and takes the server's certificate as it is, as the sites on other servers do; the cluster opens the server's port to that server alone. Setting up a server's first replica restarts the server once, for the settings replication needs. Nobody connects to a replica but the agent, and it takes no writes until it takes over. Where a server keeps its replica, its `replica` setting, is the standby pair's alone to set: the server's form doesn't offer it, and a change made through the API, by a workflow or by the assistant that sets or moves it is refused, as is any that would place it on a server no standby pair joins with the one the database server runs on. A change that leaves it out keeps it as it is, and undoing a change leaves it as the pair has it now: a replica the pair had placed doesn't come back once the pair is gone, and one it placed since stays.

A replica is seeded from its server over the network: a MariaDB replica loads a dump of every database, made in one transaction with the position it was made at, and a PostgreSQL replica is a base backup of the server. One that stops following, as when the server's binary log no longer holds what it missed, is seeded anew, emptied first; one that only can't reach its server keeps trying and catches up once it does. Before a replica takes over, a server that still answers stops taking writes, a MariaDB server by turning read-only and a PostgreSQL one by making new transactions read-only and ending the sessions it had, and the replica catches up with all it wrote; one that doesn't within two minutes isn't promoted, and the server takes writes again. MySQL and Percona Server servers keep no replicas: a standby pair dumps their databases with each copy instead.

Turning the module off stops the replicas along with the servers, turning it on starts them again, and removing it removes them and their data from the servers they ran on, even when it keeps the servers' own data, which a replica only copies. Once a server keeps no replica on a server any more, as once its standby pair is removed, the replica goes from there with its data and the user it ran as, and the server lets no replica in.

## Databases

A database lives on one server. Its settings are its name, its quota, and for MySQL-family servers its character set and collation, `utf8mb4` unless chosen.

**Create a database** on the overview, or in the command bar, asks for the account the database is for, the server, and its name; while there's no account, it offers to open one first. It offers the servers the account may use, the shared ones and the account's own, even to the account's people, who don't see the shared servers themselves; the default server comes first. A database that names no server, as one made through the API or by the assistant may, goes on the default MySQL-family server, or else on the default PostgreSQL server. **All settings** opens the full form, with the quota, character set and the database to copy.

A database is measured every few minutes. Close to its quota, at 80% unless the module's settings say otherwise, it shows up in the inbox until it no longer is, with the events `databases.database.quota_warning` and `databases.database.quota_cleared`; past its quota, writes to it are locked: its users can still read it and delete what it doesn't need, and writes come back on their own once it's under its quota again. While it's locked, nothing can be imported or restored into it or copied from it, and what was loaded into it from SQL files, such as its triggers and scheduled events, can't write to it either. **Keep taking writes past the quota** warns instead of locking.

What a database can do from its **Actions**:

- **Import SQL** loads an SQL file from the account's directory, plain or gzip-compressed, emptying the database first when asked. The file only reaches its database: it loads as a user of that database alone, never as the server's administrator, and the engine's client runs as a user without privileges on this machine with its own commands off, so a file can't run programs, read files or give anyone access to other databases. Views, triggers and routines in it run as that database's own loader, whoever the file names as their definer. A file may hold up to three times the database's quota of SQL once decompressed, or 8 GiB for a database without a quota, and only as much as fits in the free space of the server's disk, which the file is copied to before it loads.
- **Export SQL** writes the database as a gzip-compressed SQL file into the account's directory, or for a database of the server's own into `/srv/racksail/transfer`.
- **Dump** keeps a dump on the server as a restore point, with a label saying why; the newest ten are kept.
- **Restore** puts the database back as one of its dumps has it, after keeping a dump of how it is now.
- **Optimize** rebuilds its tables and refreshes their statistics.
- **Measure** measures it at once.

The **Connect** tab says where clients connect, lists the users who may use the database, opens it in Adminer, and makes a **copy** of it, on the same server or another of its family, with the same users if asked, such as for trying a change on staging first.

## Users

A user signs in to one server and gets access to the databases its grants name. A new user that names no server goes on the server of the first database it may use. An account's user can only be given databases the person giving them may see, so an account's people can't give their users the server's own databases, and read access alone to a database they may see but not change. A grant the server's admin gave stays when the account's people change the user, and they may narrow it, but not widen it again.

| Access | What the user may do |
|---|---|
| All access | Change tables as well as their rows: create, alter and drop them |
| Reads and writes rows | Read, add, change and delete rows |
| Reads only | Read |

A user can also have **remote hosts** to connect from, a limit on its **connections at once**, and a **longest query**: queries that run longer are stopped. PostgreSQL and MariaDB stop such queries themselves; on MySQL and Percona Server, Racksail does.

Passwords are kept in the panel's secret store, never in a user's settings. The **Password** tab changes a user's password to one you type, of at least twelve characters, or to a strong one Racksail makes. The server takes it over its own protocol at once. A user made for a site has its new password passed on to the site, which picks it up by itself; for other users, the apps that sign in as them need the new password too.

## Slow queries

SQL servers record the queries slower than their threshold. Every few minutes Racksail reads them, from the slow query log of MySQL-family servers and from `pg_stat_statements` on PostgreSQL, and groups them by kind: queries that differ only in their values count as one. The **Slow queries** tab of a server lists the slowest kinds of the last week, slowest in all first, with how often each ran, how long it took and how many rows it read, and an example with its values taken out.

For queries that read far more rows than they return, Racksail looks at their tables and suggests the index that would serve them, as a statement to copy. It checks the indexes the table has first, so an index that already serves a query isn't suggested again. Suggestions also show up in the inbox. Check an index against the table's other queries before you add it: every index makes writes a little slower.

## Switching engines

A MySQL-family server can switch to another engine of its family, and a PostgreSQL server to a newer version. The **Switch engine** tab checks first what stands in the way:

- **Blocking problems** stop the switch until they're dealt with, such as Aria tables, sequences or MariaDB's own column types and collations on a server moving to MySQL or Percona Server.
- **Warnings** let the switch go on once you accept them, such as MyISAM tables, which move without transactions, or JSON columns, which MariaDB keeps as text with a check.

The switch then dumps every database, keeps the old data aside, starts the new engine and loads the dumps into it, with the same databases, users and grants. Clients can't connect in the meantime.

## Adminer

Adminer is a web interface to the databases. **Set up Adminer** on the overview installs it and publishes it through the edge, with the panel's sign-in in front. It takes no passwords of its own: **Open in Adminer** on a database, or the command bar, opens it in a new tab with a one-time link that signs you in as one of the database's users with all access to it, one you may see yourself, the database's own account's users first. An account's people are never signed in as a user of the server's own, which could reach other accounts' databases. A link works once, within two minutes, and every opening is recorded in the audit log.

## Sites and apps

Other modules ask this one for what their apps need. When a site's app needs a database, Racksail makes it with its user on a server of the right engine, and a strong password the site's configuration gets; a site can also get a Valkey cache of its own, for its object cache, reached on a socket only its account can reach. A site or an app of the server's own, which belongs to no account, gets its cache on a port of the server's loopback address instead, behind a password its configuration gets. They go with the site: the site's **Databases** tab lists them, and deleting the site deletes them.

## Backups

Databases are backed up as dumps, so a backup can be restored to a server of another version of the same engine. A server's configuration is backed up with it, and a Valkey server's data when it keeps any.

An account's portable archive carries its databases, as dumps, and its users with their grants and passwords, so importing it, or migrating the account from another server, brings them back. Users that come with only a hash of their password keep signing in with it: MySQL and Percona Server 8.4 take older native password hashes, and PostgreSQL takes MD5 hashes, until the user's password next changes, when it is kept in the engine's stronger form. Racksail can't hand such a password to a site's configuration, so set a new one on the user's **Password** tab for the apps that need it. A database goes to a server of the engine it ran on, at the version it ran on when that version comes from where the engine's default does, such as PostgreSQL 15; otherwise it goes to the engine's default version, so a database from MariaDB 10.6, or from a MariaDB version Racksail only has from MariaDB's archives, loads into Debian's MariaDB 11.8.

## Settings

Under **Settings → Databases**:

| Setting | What it does |
|---|---|
| Warn at this much of a quota, in percent | When a database counts as close to its quota, 80% unless changed |
| Measure databases every so many minutes | How often databases are measured against their quotas, every ten minutes unless changed |
| Collect slow queries every so many minutes | How often slow queries are read, every five minutes unless changed |

## Turning the module off

Turning the module off stops its servers and Adminer and keeps everything; turning it on again starts them. Removing it uninstalls the engines it installed, MariaDB, PostgreSQL, Valkey, Memcached and the vendors' builds, and the servers' configuration, unless something else uses them, and deletes the databases' data unless you choose to keep it. The libraries the vendors' builds needed stay, since other software links against them too. A server made again later takes its kept data over. On a [multi-server](../cluster/) installation, the same happens on every server of the cluster the module ran database servers on, and the cluster closes the ports it opened for them.
