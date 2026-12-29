---
title: "Backups"
description: "Snapshot schedules, restic repositories, policies, restores, the key ceremony, restore tests and portable archives."
---

The backups module keeps copies of everything on the server and brings back whatever you lose: one file, a site, a database, a whole account or the whole server. It takes read-only Btrfs snapshots for quick restores, and backs up with [restic](https://restic.net/) to places away from the server, encrypted before anything leaves it. Open **Backups** in the sidebar: the overview says what is backed up, when the last backups ran and how they went, and puts whatever needs attention first.

Nothing is backed up until you set it up. The overview walks you through it in three steps:

1. **Make the backup key**, which encrypts every backup.
2. **Add a destination**, where backups go.
3. **Choose what to back up**, how often and for how long.

Racksail installs restic the first time a destination needs it, from restic's own release, checked against the checksum Racksail pins and restic's signed list of checksums.

![The backups overview once it is set up: when the last backup ran and when the next one runs, the backup key's fingerprint, a nightly policy whose last backup worked, and a destination on this server's disk that passed its integrity check and restore test](../../../assets/screenshots/backups.png)

## The backup key

Backups are encrypted with the backup key. It is the one thing you must keep to restore the server if its panel is gone, since it opens every destination's backups and the passwords and keys in them. Without it nobody can restore them, Racksail included.

**Backups → Backup key → Make the backup key** shows a new key once, in groups of four characters such as `7G2K-QW9D-…`. Save it in a password manager or on paper, somewhere that survives losing this server, tick that you saved it, and type it back. The panel keeps the key only once what you type matches, so a key nobody saved is never used. Case, spaces and dashes don't matter, and the last group is a checksum, so a mistyped key is caught before it is kept.

Making the key, and replacing it, asks you to confirm it's you, and the panel never shows it again: the key's screen only shows its fingerprint, such as `7f3a-91c2`, to tell keys apart.

### Replace the key

Replace the key when someone who knew it leaves, or once a year, which the attention inbox suggests (the backups settings change how often). **Make a new key** runs the same ceremony. Once you type the new key back, every destination moves to it: restic adds the new key to each repository and removes the old one, so the backups stay as they are and only the new key opens them. Until every destination has moved, the key's screen lists those still opening with an older key, with that key's fingerprint, so keep your saved copy of each until then.

The panel keeps every key it replaced. A destination that is away while you replace the key, such as a USB disk that isn't plugged in, still opens with the key it had, even after a second ceremony; once it is back it moves from that key to the current one. The kept keys also open the passwords and keys in backups and archives made before a ceremony, which were encrypted to the key of their day, when you restore from them on this server. Undoing a ceremony keeps the key it made as well, and the destinations that had moved to it move back.

## Destinations

A destination is a restic repository. **Backups → Destinations → Add a destination** offers:

| Type | Where the backups go |
|---|---|
| This server | A folder on a data disk under `/mnt/racksail`, a volume of its own on a storage pool, or `/srv/racksail/backups/<name>`. Quick to restore, but lost with the server. |
| S3-compatible storage | A bucket of Amazon S3, MinIO, Wasabi or any storage that speaks S3, with an access key. |
| SFTP server | A folder on any server you reach over SSH, such as another Racksail server or a NAS, signing in with a private key. |
| rest-server | A [rest-server](https://github.com/restic/rest-server) over HTTPS. |
| Backblaze B2 | A B2 bucket, with an application key. |
| An add-on's | A storage service an add-on connects, offered once an add-on that keeps backups is installed. Its settings are what the add-on asks for, written as JSON, and a token or password it needs goes in **Secret**, which is kept apart and handed to the add-on as its `secret` setting. |

For an SFTP server, **Read the server's keys** asks it for its host keys with their fingerprints. Compare the fingerprint with what the server's owner says before you choose one: every connection must find that key, so nobody can pretend to be the server. Credentials such as an S3 secret, a private key or a password are kept with the panel's secrets, never in the destination's settings.

Under **Bandwidth and compression** you can limit what backups send and what restores and checks read, in KiB a second, so backups never fill your connection, and choose how hard restic compresses.

A destination on a storage pool gets a volume of its own on the pool, with the quota you give it, which the [storage module](../storage/) makes when the destination is added. A destination on this server is never backed up itself, even when a policy takes the folder it is in.

While the disk or the pool of a destination isn't mounted, such as a USB disk that isn't plugged in, nothing is written to the system disk in its place. The destination's page and the backups say what is missing, and everything goes on where it was once the disk is mounted again. Another disk that you mount there gets a repository of its own. A repository that is gone from another server isn't made anew by itself either: give the destination another place there, or delete it and add it again.

A destination's page shows where the repository is, how much it takes, its last backup and its checks. **Check now** runs an integrity check and a restore test at once, **Give back space** forgets the backups no policy keeps and removes the data only they used, which runs on its own every few days anyway, and **Unlock** removes the locks a stopped backup left behind. Deleting a destination stops backups going there and leaves its repository and the backups in it where they are; a pool's volume stays among the storage module's kept volumes until you delete it there.

Keep backups in more than one place, such as a disk of this server and storage elsewhere, so losing the server or a provider never takes every copy.

## Policies

A policy says what is backed up, how often, where to and how long backups are kept. **Backups → Choose what to back up** asks for:

- **What**: the server itself, which takes the panel's settings, people and secrets and the data that belongs to the server rather than an account, so the whole server can be restored; every account, those opened later too; the accounts on some hosting plans, those opened on or moved to them later too; or some accounts; further folders under `/srv/racksail` or on a data disk; and patterns of what to leave out, such as `*.tmp`, beside the caches each module already leaves out.
- **How often**: every hour, every day or every week.
- **How long**: how many hourly, daily, weekly, monthly and yearly backups are kept, and how many of the newest whatever their age. A daily policy keeps 7 daily, 4 weekly and 6 monthly backups unless you say otherwise.
- **Where**: one or more destinations, each of which gets every backup.

Each backup takes every resource's data as its module says: a site's files without its caches, a mailbox's mail, an app's volumes, a VM's disks. Databases are dumped, each with its engine's own tool, so a database comes back consistent rather than as files copied while they changed. Dumps are written while everything goes on running, those of databases last, right before the files that sites and apps keep beside them are read. The settings of an account's resources go with its backup too, so a site deleted since can be made again.

Data on Btrfs is read from a read-only snapshot taken for the backup, so a backup sees every file as it was at one moment. Apps are paused only for the moment the snapshot takes and go on after it, whatever becomes of the backup. One that can't be paused is snapshotted while it runs. Subvolumes inside a folder, such as the volumes of a pool, are snapshotted with it. Data on other filesystems, and a folder with something inside that can't be snapshotted, such as another disk, is read as it is, which the log of the backup's job says.

**Back up now** on a policy's page starts a backup beside its schedule. Its page lists the backups it ran, how each went at every destination, what it added, and what it couldn't take, such as a file that couldn't be read. **Pause** stops a policy's backups without forgetting any.

### When backups run

Backups run at the lowest CPU and disk priority, in a sandbox that can only write to the backups' own folders, so sites and services always come first. They are spread out: each policy's hourly backup has a minute of its own within the hour, and daily and weekly backups a moment of their own within the backup window, from 01:00 UTC for five hours unless the settings say otherwise, so they never all start at once and the same policy starts at the same time every day. The settings also say how many backups run at once, one unless you raise it.

A backup asks each of its destinations whether it answers before it starts. One that doesn't is left out, and one that stops answering halfway gets nothing more of that backup, which its page says with the reason. The other destinations get all of it, and the next backup asks again.

A backup goes on without what can't be read just then, such as a database that doesn't answer. Everything else is backed up, the backup's page says what is missing and why, and **Restore** marks the restore point as incomplete. Such a backup never has a complete one deleted, and goes itself once enough complete ones came after it. The same goes for what is on a storage pool that isn't mounted, or that a disk is missing from. For ten minutes after the server started, a backup waits for its pools to be there first.

A backup that is under way when Racksail is updated or the server restarts goes on afterwards with what isn't backed up yet, and counts as one backup. Checks, scheduled snapshots and copies to a standby that were cut off are done then too.

### Hosting plans

On a server with [hosting plans](../hosting/), an account's plan says how often its account is backed up and how many backups are kept. A policy that takes accounts on a plan backs them up no more often, and keeps no more of their backups, than their plan allows; an account whose plan takes no backups is left out. Turn on **Follow the hosting plans** and the policy backs each account up exactly as its plan says. Changing a policy to ask more of an account than its plan allows is refused, saying which plan leaves it out. An account's own people see their plan's backup policy on their overview.

Where a plan's backups go is up to the policies that take its accounts. Choose **The accounts on some hosting plans** under **What to back up**, tick the plans, and the policy takes every account on those plans, those opened on them or moved to them later too, and none that leave them, so one policy can send the accounts on a premium plan to storage elsewhere while another keeps the rest on a disk of the server. Snapshot schedules and replications can take the accounts on plans the same way.

## Snapshot schedules

A snapshot schedule takes read-only Btrfs snapshots of what it targets every few minutes, every hour by default, and keeps 24 hourly and 7 daily ones unless you say otherwise. A snapshot takes no time and only the space of what changed since, so it's the quickest way back from a mistake: a file deleted ten minutes ago comes back from the last snapshot. Subvolumes inside what it targets are taken too, but not the snapshots other programs keep there. Folders that lie directly on a Btrfs pool, such as those on a pool that came from another server, share one snapshot with everything else that lies there, so what you delete from any of them takes up room until the snapshots that hold it are gone. Snapshots stay on the server's own disks, so they don't replace backups. Find them under **Backups → More → Snapshot schedules**.

Racksail also snapshots on its own before risky work: before a change that deletes something, before an app's update, before a restore replaces what is there. These snapshots are restore points too, kept for a week, or as long as the change is kept.

## Restore

**Backups → Restore** is the time browser. Choose a moment on the left, newest first, or **Go back to** a date to see older ones; narrow the list to backups, snapshots or what was taken before changes and updates. A moment shows what it holds:

- **Sites, databases and more**: tick one to put its data back. A database is loaded from its dump, and a DNS zone gets its records back as the backup has them, in changes the restore's preview lists. **Back into itself** can instead be another resource of the same kind, such as a new database for a copy you want to look at.
- **Files and folders**: open folders as you would in a file manager, and tick what to bring back.

By default only what is missing comes back and everything else stays as it is; **Replace what is there** puts it all back as it was. What comes back has the date, the owner and the permissions it had. A folder never makes way for a file. A restore that finds nothing in the backup at what you ask for, or a folder without any files in it, fails and says so. One that finds part of it puts that back, and **Backups → Restores** names what the restore point holds nothing of, such as the files on another disk that was mounted in a folder when the folder's snapshot was taken. **Restore to another folder** brings files back below another folder, keeping the paths they had, so you can compare before replacing anything.

Where the data is on Btrfs, every restore first snapshots what it replaces, so it can be put back too: **Backups → Restores** lists every restore with how far it is, and **Put back** on one that has ended brings back what it replaced. A restore runs as a job you can follow, above the backups' priority, since someone waits for it, and it never waits for a backup to finish first. If the destination is giving back space just then, that stops for the restore and is tried again the next day. When Racksail is updated or the server restarts in the middle of a restore, it goes on afterwards from where it was: what is in place stays, and what was brought back by then isn't fetched again.

A restore brings everything back and checks it before it puts any of it in place. Databases are loaded first and the files follow, so a site whose files are back finds its database there. What goes to a shared folder or a storage pool is brought back on the disk it belongs on, so a folder larger than the system's disk comes back too. That disk needs room for it beside what is there until it is in place.

When you restore several things at once, one that can't come back doesn't hold up the others: a file that is damaged in the backup, a folder that doesn't fit on its disk, one on a storage pool that isn't mounted, which would fill the system's disk instead, or a database that can't be loaded. The others are put in place, and **Backups → Restores** says what isn't back and why, such as how much room there is. Free some space, mount the pool or repair the database, then choose **Try again**: it puts back only what is missing, and leaves what came back as it is by then.

A site, an app, a stack or the mesh network whose files a restore puts back runs on until everything has been brought back and checked. Then it stops, what is there is replaced, and it starts again, also when the restore fails or you cancel it. One whose database is restored stops while that is loaded, so nothing writes to it meanwhile. One you stopped yourself stays stopped. A site or an app that was deleted and is made again starts once its data is there, rather than on empty folders. If something that has the files open can't be stopped, the restore fails before it touches anything.

A site that is deployed goes on with the release that was live when the backup was made. The releases made since that are still on the server stay, so you can go forward to one again on its **Deploys** tab.

A database that keeps a log beside its files, as the SQLite, PostgreSQL, MariaDB or MongoDB inside an app do, plays that log back when it starts. So with **Replace what is there**, a log that was written since the backup goes with the files it was written for, and the backup's own log comes back with them. An SQLite database you restore as a single file brings its log along.

A backup of an account also offers **Restore the whole account**: everything of the account comes back as the backup has it, what was deleted since is made again from the settings the backup kept, what is still there gets the settings back that its module puts back, such as a zone's records, and every resource's data is put back, in one change you preview first.

Every site, database, mailbox, app and VM has a **Backups** tab listing the moments it can be restored from, and the command bar offers **Restore … from a backup** on its page.

### Restores for your customers

An account's own people see their account's backups, nothing else: its overview, the moments it can be restored from and its restores. They restore files and their resources' data themselves, into their own folders, and **Back up now** backs their account up beside its schedule, as often as their plan backs it up: once a day on a daily plan, once an hour on an hourly one, and never on a plan that takes no backups. The panel says when the next one can be asked for. Admins aren't held to it.

## Account archives

An archive holds every site, database, mailbox, DNS zone and setting of an account, with their data, in the portable format every Racksail server and the [migration module](../migration/) read. **Backups → Archives** makes one to download or to move the account. Its passwords and keys are:

- **Encrypted** to the age recipients or SSH public keys you give, or to the backup key when an admin leaves them out, and come back as they were when the archive is imported with the key that opens them.
- **Left out**: importing makes new ones, which you then set.
- **In plain text**, for an archive that stays on the server.

Archives are deleted after a week, or as the settings say. **Import an archive** takes in one that is on the server, such as one uploaded into the account's files with the file manager, and previews what each module makes again from its manifest, which is read out of the archive without unpacking anything. Once you apply it, a job copies the archive where only Racksail reaches it, unpacks it no further than its manifest says, checks every file, and puts the data in place. The job starts however the change is applied, from the preview or later from the changes screen, and a client of the API that sends the import again with the same `Idempotency-Key`, as after losing the answer, gets the same change, job and skipped items back rather than a second import. An archive that unpacks to more than the server has to spare, or than the account's plan leaves of its disk space, is refused before anything is made, and one that turns out not to be what its manifest says, or changed after the preview, is stopped and what its import made is undone. Domains can be renamed on the way, such as to import a copy of a site under a new name.

## Restore tests

A backup is only as good as its restore. Once a month, at a quiet time of its own, every destination's repository is checked, part of its data read back, and a sample of its newest backup restored into a scratch folder and compared with what the backup says it holds. Each month's check reads back another twelfth of the destination, so a year reads all of it, but no more than about 200 GB at once of one that isn't on the server. Backups and restores go on beside a check. **Backups → Restore tests** lists every check and test with what it found wrong. A failure goes to the attention inbox and your notification channels, as a failed backup does.

## Replication to a standby

With the [multi-server module](../cluster/), a replication copies the subvolumes that hold what it targets to another server of the cluster every 15 minutes, or as often as you say, with Btrfs send and receive over the agents' mutual TLS. Each copy sends only what changed since the last, and the standby keeps the last three of each subvolume, so it can take over with data as fresh as the last copy. Folders that lie directly on a pool, in no subvolume of their own, go only with a replication of the whole pool, since one of them can't be sent without the others; the log of the replication's job names what it leaves out. While a pool that holds something it targets isn't mounted, no copy is made, so the standby keeps the ones that have everything. Deleting a replication, or removing the backups module without keeping its data, deletes the snapshots it sent from and the copies the standby keeps. Find replications under **Backups → More → Replication to a standby**.

## On a cluster

With the [multi-server module](../cluster/), what an account runs on another server of the cluster, such as its sites and its SFTP users' folders, is on that server, as are the databases of a database server there. Policies, snapshot schedules, replications, restores and account archives reach it there, through that server's agent:

- **A backup** runs restic on each server an account's data is on, installing it there the first time, and makes a backup of its own there at each destination, which the run counts. A local destination is a folder of the panel's own server, out of the other servers' reach, so what runs on them goes only to destinations reached over the network, such as S3, SFTP or a rest-server: a run that also backs up to a local destination ends partial, its problems naming what it left out there and the server it runs on. A server that can't be reached is named among the problems too, and the rest is backed up.
- **A snapshot schedule** takes the snapshots of what runs on each server there, and deletes them there as it stops keeping them. While a server is down, the schedule takes the others' and says what it went without, and the snapshots that server keeps go once it answers again.
- **A replication** sends the subvolumes of every server to the standby, which keeps those of each server apart. While one of them can't be reached, it sends nothing, so the standby's copies are all of the same moment.
- **A restore** puts the data back on the server each resource runs on now, and an account's files on the account's server, taking a snapshot of what it replaces there first. A snapshot comes back only on the server it was taken on: once what it holds moved to another server, restore it from a backup.
- **An account's archive** writes the data of what runs on another server there, and brings it into the archive on the panel's own server.

An archive is imported only into an account on the panel's own server, so move the account there first. Restoring the whole server puts back what ran on the panel's own server: what runs on the other servers is still there, and isn't put back over. Removing the backups module deletes what it left on the other servers too, as on the panel's own.

## Restore the whole server

To bring a server back after reinstalling it, or onto new hardware, install Racksail, then open **Backups → More → Restore this server**. Say where the backups are, as the old server's destination had it, with its credentials and the backup key as you saved it. Nothing you give is kept. Choose a backup taken by a policy that backs up the server itself, and type the confirmation word.

The panel's settings, people and secrets come back first. They take the place of the new panel's, which restarts as the old one, with its secrets' key sealed for the new machine. How far the old server's setup wizard got comes back too, so a server whose wizard was finished or closed doesn't offer it again. What the new panel had is kept aside under `/var/lib/racksail/backups`. Sign in again with the old server's people once it has restarted.

That panel sets up everything its settings describe, then puts the data back: that of the accounts, that of the server, and the further folders its policies take. Each thing comes back from the newest backup that holds it, up to the one you chose, whichever policy and destination that belongs to. **Backups → Restores** lists how far it is. An app, a share, a volume or a virtual machine has a restore of its own, so nothing else waits for one that takes hours. An app starts once its own data is back, and what is in the shares and folders you gave it too, since it would take what isn't there for deleted. A site starts once its files and its database are back.

A restore that fails is tried again after 10 minutes, after an hour and after 5 hours. If it still fails, the attention inbox names what isn't back. Use **Try again** in the list of restores once you've dealt with the cause, or **Delete** to go on without what it was to put back. When all is back, an event says so, and which things no backup holds.

Meanwhile nothing is backed up, snapshotted or copied to a standby on schedule, for a day at most. Backups you start yourself, and those after that day, go without what isn't back yet and say so. The good backups you have of it are kept.

A backup made by a newer version of Racksail than the new server runs is refused before anything changes: update Racksail there first, then restore again. One made by an older version is fine.

Files that are still on the server's storage pools, as after only its system disk was lost, stay as they are, since they are newer than any backup. A folder on a pool comes back from the backup only when it was gone or had no files in it once the pool was mounted, and **Backups → Restores** names those that stayed. To have the backup's files there instead, restore them afterwards with **Replace what is there**. They keep their owners too: files name those by number, and the users and groups of shares and services get the numbers they had on the old server.

The backup of a server that runs from a [USB stick](../../install/usb-stick/) also has what its stick keeps, such as its name, network and keys. A new server that runs from a stick takes those over too, and waits with everything but its pools until you choose the one for its data. Such a server also keeps an encrypted copy of the panel's settings on its stick, which brings them back without a destination.

## Settings

Under **Settings → Backups**:

| Setting | What it does |
|---|---|
| Backups that run at once | How many backups, checks and restore tests run at the same time, from 1 to 4; 1 unless changed. One that has taken three hours, such as the first backup of a large disk, no longer keeps others waiting |
| Hour the backup window starts, in UTC | The hour daily and weekly backups start from, 1 unless changed |
| Hours the backup window lasts | How many hours daily and weekly backups are spread over, from 1 to 24; 5 unless changed |
| Days between giving back space | How often each destination gives back the space of backups no longer kept, from 1 to 90 days; 7 unless changed |
| Check and test-restore every destination monthly | Whether each destination is checked and test-restored once a month; on unless turned off |
| Most a restore test restores, in MB | How much a monthly restore test restores at most, from 16 to 10240 MB; 256 unless changed |
| Days snapshots before risky changes are kept | How long the snapshots taken before risky changes are kept, unless the change asks otherwise, from 1 to 365 days; 7 unless changed |
| Days account archives are kept | How long account archives made for download are kept, from 1 to 90 days; 7 unless changed |
| Days before a new backup key is suggested | How old the backup key gets before the panel suggests a new one, 365 days unless changed; 0 never suggests one |

## From the command line

Everything here is in the API, so the `racksail` command does it too:

```sh
racksail backups policy run POLICY-ID              # back a policy up now
racksail backups restore points --source backup    # list the backups you can restore from
racksail backups destination check DESTINATION-ID  # check a destination and test a restore
racksail backups destination tests                 # how the checks and restore tests went
```
