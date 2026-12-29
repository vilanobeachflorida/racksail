---
title: "Storage"
description: "Disks and their health, pools of Btrfs, mdadm, ZFS or parity disks, a cache in front of them, and replacing a disk that fails."
---

The storage module looks after the server's disks and the pools you keep your data on. It reads every disk's health, tests new disks before they hold anything, joins disks into pools with the redundancy you choose, and walks you through replacing a disk when one fails. Open **Storage** in the sidebar: the overview puts whatever needs attention first, a failing disk before a pool filling up.

Nothing here changes a disk without a preview first. A change that destroys data lists what it destroys in red, and asks you to type the disk's serial number or the pool's name before it applies. Taking existing disks in never formats them.

## Disks

**Storage → Disks** lists every disk the server sees: its model, serial number, size, whether it spins, and what uses it now: the system, a pool, or nothing. Choose **Watch** for the disks you care about, or **Watch all**, which includes the disk the system runs from. For a watched disk, Racksail installs smartmontools the first time it is needed, reads the disk's SMART data, and tells you when it starts to fail:

- **Failing**: the disk itself says so, a self-test failed, a SMART attribute is past its threshold now, or it is too hot.
- **Needs attention**: it moved sectors that failed, has sectors it couldn't read, wears out, runs warm, or a SMART attribute that warns of failure was past its threshold in the past.
- **Gone**: a watched disk is no longer in the server.

Each of these shows on the overview and in the attention inbox, and goes out as an event to your notification channels. A disk that sleeps isn't woken just to be read.

An attribute that was past its threshold only in the past, which smartctl shows as `In_the_past`, needs attention only if it is one of the `Pre-fail` attributes, which warn of failure. An `Old_age` attribute tells of age or wear instead, such as the airflow temperature a disk once reached on a hot day, and isn't a problem by itself.

A disk's page shows its temperature, how long it has run, its sector counts, its latest self-test and its SMART attributes. **Short test** and **Long test** start a self-test, which the disk runs while it keeps working. **Edit** sets what you call the disk, its own temperature limits, and **Spin-down**: after how many idle minutes hd-idle spins it down. A parity pool reads only the disk that holds the file you open, so the others can sleep.

Racksail tells disks apart by their serial numbers, so a disk you move to another port stays the same disk. Some USB docks give every disk in them the same number. Racksail then does nothing to any of those disks, since it can't tell which one you mean: keep only one of them in the dock, or connect the others another way, such as by SATA.

### Burning in a new disk

Disks that fail early usually fail in their first hours. **Start burn-in** on a new disk's page writes four test patterns across the whole disk and reads each back, then runs a long self-test, and compares the disk's SMART counters before and after. It destroys everything on the disk, so it only runs on a disk nothing uses, and asks for the serial number. One pass over a 4 TB disk takes two to three days; a job follows the test and tells you whether the disk passed. Several disks can burn in at once, and the server stays yours to change meanwhile. **Stop burn-in** ends it early.

**Wipe** removes a disk's partition table and every filesystem, RAID and ZFS signature, so a disk that held something else can join a pool.

## Pools

A pool joins disks into one place, mounted at `/mnt/racksail/<name>`. **Storage → Pools → New pool** asks what kind of pool, which disks, the layout and a name, shows how much it holds and how many disks it can lose, and previews creating it. Only disks nothing uses are offered. Creating a pool formats its disks, so it applies only once you type the pool's name. The API asks for the name again too: a request that creates a pool on disks it formats, its preview included, carries the name in `confirm`, and `racksail storage pool create` asks you to type it, or takes it in `--confirm` alongside `--yes` in scripts. Taking disks in formats nothing and needs no name.

| Type | Layouts | Good for |
|---|---|---|
| Btrfs | single, RAID 1, RAID 1C3, RAID 10 | General use. Checksums, snapshots and quotas; disks of different sizes; disks added or taken out later. |
| RAID array (mdadm) | RAID 1, 5, 6, 10 | Fast, well-known Linux RAID with XFS or ext4 on top, and spares that take a failed disk's place. Disks of one size. |
| ZFS | single, mirror, RAIDZ1 to RAIDZ3 | Checksums, snapshots and quotas, for those who know ZFS. Optional; see [ZFS](#zfs). |
| Parity pool | data and parity disks | Media and large files that change little. Disks of any size, each with its own filesystem; only the disk in use spins; a lost disk's files are rebuilt from parity. |

**Make it the default pool** sends shares, apps and backups there unless they ask for another. Pools are scrubbed once a month, reading their data back and checking it: a Btrfs or ZFS pool against its checksums, repairing what it can from its other copies, an mdadm array its disks against each other, and a parity pool part of its data against its parity, as [Parity pools](#parity-pools) explains; **Scrub now** starts one. A pool's page shows its space, the disks with their state, its last scrub, and **Full in about N days** once a few days of measurements show how fast it grows. Settings decide how full is too full and how soon is too soon; the inbox warns before either.

From a pool's page:

- **Add a disk** formats a free disk and adds it: to a Btrfs pool, as a member or spare of an array, or as a data or parity disk of a parity pool. An array reshapes onto a new member in the background, which takes hours, and its filesystem grows into the space once it has.
- **Change layout** converts a Btrfs pool, such as from single to RAID 1 once it has a second disk, while it stays in use. Only what isn't in the new layout yet is rewritten.
- **Take out** removes a disk where the pool keeps all its data without it. A Btrfs pool moves the disk's data onto its other disks, which need room for it, and a job follows the move; the disk stays in the pool until nothing is left on it, shown as **Being emptied**, and if the move fails it stays with its data. Taking a pool down to one disk first moves its metadata's two copies onto that disk, since RAID 1 needs two disks. An mdadm array gives up a spare, or one disk of a mirror. A parity pool gives up its highest parity level and survives one disk failure fewer. A parity pool's data disks hold files nowhere else, and a ZFS pool keeps its disks, so those are only ever replaced.
- **Replace** puts a new disk in the place of one that fails or is gone, and rebuilds what it held. A job follows the rebuild and tells you when the pool is healthy again.
- **Delete the pool** unmounts it and stops using its disks. What is on them stays until they are wiped or join another pool.

### When a disk fails

A pool with redundancy keeps working when a disk fails or is pulled, and tells you it is degraded. Replace the disk as soon as you can: until then, one more failure loses data.

- **Btrfs**: the pool runs on the disks it has. From then on it is mounted without the missing disk, after a restart too, which Btrfs only does when asked. What it writes meanwhile keeps one copy. **Replace** adds the new disk, writes what the old one held anew from the other copies, converts what was written with one copy back to the pool's layout, and then takes the old disk out of the pool. A pool in the single layout keeps one copy of its data, so what was on a lost disk can't be rebuilt: copy what is left elsewhere and restore the rest from a backup.
- **RAID array**: a spare takes the failed disk's place at once; otherwise **Replace** rebuilds onto the new disk, or copies onto it while the old disk still works.
- **ZFS**: **Replace** resilvers onto the new disk, which takes the old one's place in the pool.
- **Parity pool**: **Replace** formats the new disk, mounts it where the old one was, rebuilds its files from parity, and syncs parity again. A data disk that is still in the server is only replaced once the pool's parity can give back what it holds, which takes a parity disk, and parity that is built and that SnapRAID can read.

### Parity pools

A parity pool keeps each data disk's own filesystem, XFS unless you choose otherwise, mounted at `/mnt/racksail/<pool>.<slot>`, and shows them as one folder with mergerfs. The filesystem, and each disk's slot and role, stay as the pool was made: a change that leaves them out keeps them, and one that names others is refused, since the disks would have to be formatted again. SnapRAID keeps parity of the data disks on the parity disks, each at least as large as the largest data disk, and larger still when a data disk is nearly full: many small files take more parity than they hold, and sparse files, such as virtual machines' disk images, count at their full size. When the parity disks have no room for the parity of all the files, the sync fails and the pool's page says so; the sync's log in **Monitoring → Logs** names the files that don't fit. SnapRAID suits files that rarely change, so virtual machines' disk images and other files that change all the time are better left out of parity: name their folders, such as `/domains/`, in **Left out of parity** under **Advanced** in the pool's settings, and back them up instead.

A new folder goes on the data disk with the most free space, and files go on the disk their folder is on, so a film and its subtitles, or an album's songs, are read from one disk. Once that disk has less than 4 GB free, the folder's new files go on the disk with the most free space instead: a folder can grow until the whole pool is full, while each file has to fit on one disk. A data disk you add gets new folders right away. What you move or rename within the pool stays on its disk, so moving even a large folder takes no time. Add-ons can choose other rules through the hook `system.mergerfs.config`.

Parity is brought up to date every night at 02:30, and a scrub checks the oldest 8% of the data every month. **Sync parity now** catches up at once. A pool's first parity is built as soon as it has a parity disk and is writable, which for large disks takes a day; until it is, the pool's page says so, and a disk that fails loses its own files. Add a second parity disk once that first build is done: the build covers the parity disks the pool had as it began, so the panel refuses another until then. A parity disk added later is built on its own from the data, and the pool's syncs wait until it is. A sync, a scrub and a rebuild of the same pool never run at once: one that starts while another runs waits for it to finish. While one runs, the pool's page shows how much of it is done and about how long the rest takes. A sync and a rebuild share the disks with whatever else uses them, while a scrub waits for it, so a pool that is busy, as when a media server looks through its films at night, makes each of them take longer.

A parity pool's scrub repairs nothing. When it, or a sync, finds blocks that don't match what was synced or can't be read, SnapRAID marks them damaged, the pool needs attention, and its page lists the files that hold them, up to 100 of them with how many there are in all. **Repair damaged files** there rewrites those blocks from parity and checks them again, in the background, and a job reports what it repaired and what it couldn't. It repairs only files that didn't change since the last sync, and needs every disk of the pool in the server. A file whose damaged blocks the parity can't give back is renamed with `.unrecoverable` added to its name, and the pool's page lists those files: restore them from a backup. Their blocks stay marked until the next sync takes the renamed files for deleted, so another repair waits until then. Damaged blocks often come from a failing disk, cable or memory rather than from the files themselves, so check the disks' health, and the server's memory, before repairing many.

SnapRAID's list of the pool's files, which says where each one's blocks are in the parity and what they should read as, is on every disk of the pool, in `.snapraid.content` at its top. When the copy SnapRAID reads is damaged, the run goes on with a whole one from another disk, and the damaged one is written anew. When none can be read, parity can't be brought up to date, and can't give back the files of a disk that fails, so the pool needs attention until you **Build parity from scratch** on its page. That gives up what the parity holds and works it out anew from every file on the pool's disks, in the background, which takes hours, or a day for large disks. The files stay as they are, and the pool stays usable, but until it is done a disk that fails loses its own files, and a file that is damaged already is taken as it is, so repair damaged files first if SnapRAID still can.

**Build parity from scratch** is also in the **Danger zone** at the bottom of the pool's page, for parity that reads fine but that you can't trust, such as what a server with failing memory wrote. Replace the memory and [test it](../monitoring/#test-the-memory) first: failing memory damages the new parity just as it did the old, and a list damaged on every disk at once is a sign of it.

Parity covers files as they were at the last sync: a file written since then is only on its own disk. The same goes for a file that was still being written while the sync ran, such as a download: the next sync takes it up. If a data disk fails, its files come back from parity onto the disk that replaces it; if two disks fail with one parity disk, the files of the others are still whole on their own disks. Parity is not a backup, so keep backups of what matters with the [backups module](../backups/).

### Cache

**Storage → Cache** puts a fast pool, usually SSDs, in front of a parity pool. New files land on the cache while it has more free than you ask for, and the mover moves them onto the pool's disks every night at 03:40, or on the schedule you set. Writes are fast and the disks can sleep meanwhile. Until the mover runs, those files are only as safe as the cache pool, so give it redundancy, such as two SSDs in RAID 1. The free space you set applies to the cache alone; the pool's disks keep their own small reserve. The mover waits while a parity sync or scrub runs, so parity is never computed from files on the move. If the mover fails, such as when the pool's disks are full, the pool needs attention until it runs again.

When you remove a cache or switch to another, what the old cache still holds stays in the pool's folder: the pool keeps showing those files, but puts no new ones there, and the mover starts moving them onto the pool's disks with the change, then runs on the cache's schedule or, without a cache, every night at 03:40, until none are left. Each run empties the old caches first, removing the folders their files leave behind, and then moves the files of the cache you use, so one old cache that keeps a file never holds up the rest. The pool and the storage overview say so meanwhile, and the old cache's pool can't be removed until the files are off it. If an old cache can't be read in full, such as when one of its folders gives read errors on a failing disk, the pool needs attention and keeps that cache until it can be read: check the disks of the pool it is on. Files a cache left where the pool doesn't show them, such as on a cache pool that wasn't mounted when the cache was removed, are found and moved the same way once that pool is mounted again.

## ZFS

ZFS can't ship with Linux itself, so it is optional software, compiled on the server with DKMS when you first need it. **Settings → Storage** takes you through it:

1. **Allow ZFS**, which lets the storage module install it. Nothing is installed yet.
2. Create or take in a ZFS pool. ZFS installs, and its kernel module is compiled for the server's kernel, which takes a few minutes.
3. With Secure Boot on, the firmware only loads kernel modules signed with a key it trusts, and the ZFS module is signed with a key of this server's. Choose a one-time password and **Enroll the key**.
4. Restart the server with a screen and keyboard at hand, or a remote console. A blue screen asks about the key: choose **Enroll MOK**, **Continue**, **Yes**, type the password, then **Reboot**. ZFS loads from then on, and the pool you created in step 2 is made.

Without Secure Boot, steps 3 and 4 aren't needed.

A ZFS pool made elsewhere, such as by TrueNAS or Unraid, shows up under [Take in disks](#taking-in-existing-disks) before ZFS is installed, found by what its disks say; its layout shows once it is in. Taking it in installs ZFS first, as step 2 does.

On a server installed to a disk, step 2 sets ZFS up as you would by hand on Debian, and the preview lists each part:

- Debian keeps ZFS in its `contrib` component, which a server doesn't have. The storage module turns `contrib` on for ZFS alone, from the Debian mirrors the server's own apt sources name: `/etc/apt/sources.list.d/racksail-zfs.sources` adds it, and `/etc/apt/preferences.d/racksail-zfs.pref` lets apt install from it only what Debian builds from ZFS's source package, `zfs-linux`. A server whose own sources have `contrib` gets neither file, and adding `contrib` to them later removes both.
- The headers of the kernel the server runs are installed, which DKMS compiles the module against, with the package that brings those of each kernel update, such as `linux-headers-amd64`.
- Installing `zfs-dkms` compiles the module. If that fails, `/var/log/racksail-zfs-build.log` has what the compiler said, and the step that failed says so.

Each kernel update brings its headers, and DKMS compiles the module for the new kernel as it is installed, before the server restarts into it. When the module isn't compiled for the kernel the server starts with next, as when its headers' package was removed, **Settings → Storage** says so; the storage module installs that kernel's headers the next time it checks the ZFS pools, within a quarter of an hour, which compiles it, so restart once the message is gone. A server that restarts into a kernel without the module has its ZFS pools offline until that check compiles the module for the kernel it runs and loads it. Debian's archive keeps only the newest kernel's headers, so a server that hasn't installed its updates for a while is asked to install them, kernel included, and restart before ZFS can be compiled.

A server that runs from a [USB stick](../../install/usb-stick/#zfs) compiles ZFS in step 2 and keeps it on the stick, so it's there after each start.

## Volumes and snapshots

A volume is a place on a pool for one share, app, VM or backup: a Btrfs subvolume or ZFS dataset with its own quota and snapshots, or a folder on a pool that has neither. Other modules make the volumes they need, which you find under **Storage → Volumes** and on their own pages. **Take a snapshot** keeps a volume as it is; **Restore** puts it back as a snapshot has it, losing what was written since, and asks for the volume's name. Snapshots on a schedule come from the [backups module](../backups/). A volume goes with what it was made for, never before it: while the share, app, VM or backup destination still keeps its data there, the volume can't be deleted on its own, and deleting that share, app, VM or destination deletes the volume with it, or keeps it. When what a volume was made for is removed with its data kept, the volume stays as a kept volume, closed to everything else, until you delete it.

## Taking in existing disks

**Storage → Pools → Take in disks** finds data on disks nothing uses yet: mdadm arrays, ZFS pools, Btrfs filesystems, disks with filesystems of their own, such as the data disks of an Unraid array, and encrypted disks. Choose what to take in and it becomes a pool, mounted read-only, so nothing on the disks changes while you check that everything is there. Nothing means nothing: not a byte is written to them, their file systems' journals included, so they can go back into the server they came from, where an old array's parity still fits them. Only a disk that wasn't unmounted cleanly, as after a power cut, is written to once: the changes left in its journal have to be made before its files can be read, and the preview says so. **Make writable** on the pool's page then makes it a pool of this server's. The apps and file servers that use it stop for that moment and start again, which takes a few seconds. When another program has something open on it, such as a terminal in one of its folders, nothing is interrupted: the pool's page names the program, and Racksail tries again by itself. For a parity pool, this formats the parity disks and builds parity anew from the data disks, which takes hours; the data disks keep their files. A ZFS pool taken in read-only is mounted at its place under /mnt/racksail with its datasets below it, as they sat below the pool's own mount point. The [Unraid migration](../../migration/unraid/) takes an Unraid server's array and pools in the same way.

### Checking the files and sharing folders where they are

A pool's page lists the folders at its top under **Folders at the top of the pool**, for a parity pool those of all its data disks together, as the pool shows them, so you can see that the old server's folders are all there. Racksail reads only that one folder, without opening the folders inside it or writing anything, so the list works on a pool that is still read-only and comes up at once however many files a folder holds. It leaves out hidden folders and Racksail's own: those it makes volumes in, `shares`, `apps`, `vms` and `backups`, SnapRAID's files, and on a server that runs from a USB stick the folder of the server's own data.

With the [shares module](../shares/#a-folder-already-on-a-pool) on, **Share** beside a folder opens a new share of that folder where it is, named after the folder. Nothing is copied or moved: the folder becomes the share's volume as it is, and the folder and its files keep their owners and permissions, now and once the pool is writable, as the shares the Unraid migration takes in place do. So apps such as Plex that you give the share reach the files too. While the pool is read-only, so is the share; once you make the pool writable, turn **Read-only** off in the share's settings for people to change its files. A folder that is shared already shows its share instead, and a folder is shared only once, never inside or around a folder another volume has. Deleting the share leaves the folder and its files where they are.

### Encrypted disks

Disks encrypted with LUKS, as Unraid encrypts an array's or a pool's disks, are taken in with their key: the passphrase the old server opened them with, or its key file, such as the `keyfile` Unraid keeps. Racksail installs cryptsetup the first time, opens each disk read-only with the key and mounts what is inside; choose the filesystem the disks hold, XFS unless you chose another on the old server. The pool keeps the key as a secret, never in its settings, and opens its disks with it again after every restart. If the key was wrong, nothing is opened and the pool says so: **Give the key again** on its page, which works while it is read-only.

**Make writable** opens the disks read-write. A parity pool's parity disks are then encrypted with the same key before parity is built on them, since parity holds what the data disks hold, and so is every disk that joins the pool or replaces one of its disks. A Btrfs or ZFS pool taken in encrypted, such as Unraid's encrypted cache pool, adds, replaces and removes disks as the server's own pools do: a disk that joins it is encrypted with the same key and opened before Btrfs or ZFS takes it in, a replaced disk stays in the pool until the pool has let it go, and a disk that leaves has its container closed once it is out, with what it held still encrypted. Keep the key somewhere safe yourself too: without it, nothing on the disks can be read.

### Unraid disks formatted with ZFS

Unraid can format each array disk with ZFS, as a ZFS pool of its own named after its slot, such as `disk1`. Such a disk is taken in as a data disk of the parity pool like the others: its ZFS pool is imported read-only where the disk is mounted, and read-write once the pool is writable. This needs ZFS, so allow it first, as [ZFS](#zfs) explains. A disk that replaces it later is formatted with the pool's own filesystem.

## Settings

**Settings → Storage** says how disks and pools are watched, under **Disk health**:

| Setting | What it does |
|---|---|
| Watch every disk with smartd | Whether smartd watches every disk and runs their self-tests; on unless turned off |
| Short self-tests | How often disks run their short self-test: daily, weekly or never; weekly unless changed |
| Long self-tests | How often disks run their long self-test: weekly, monthly or never; monthly unless changed |
| Hour self-tests start at | The hour self-tests start at, from 0 to 23; 2 unless changed |
| Warning temperature, °C | The temperature of a disk that is a warning, unless the disk says otherwise, from 30 to 80; 50 unless changed. An NVMe drive, which runs warmer, may be 20 °C hotter |
| Critical temperature, °C | The temperature of a disk that is critical, above the warning one, from 35 to 90; 60 unless changed. An NVMe drive may be 20 °C hotter here too |
| A pool needs attention when it is this full, % | How full a pool gets before it needs attention, from 50 to 99; 85 unless changed |
| Warn this many days before a pool fills | How soon a pool may fill, at the pace it grows, before it needs attention, from 1 to 365 days; 30 unless changed |

## Alerts, charts and automations

What the overview and the inbox show also goes out as events, which notification channels, webhooks and automations can follow: `storage.disk.health_failed`, `storage.disk.health_warned`, `storage.disk.health_recovered`, `storage.disk.disappeared` and `storage.disk.returned` for disks, `storage.disk.burn_in_passed` and `storage.disk.burn_in_failed` for burn-ins, `storage.pool.degraded`, `storage.pool.faulted` and `storage.pool.recovered` for pools, `storage.pool.rebuilt` and `storage.pool.rebuild_failed` for replacements, `storage.pool.repaired` and `storage.pool.repair_failed` for repairs of a parity pool's damaged files, and `storage.pool.disk_removed` and `storage.pool.disk_removal_failed` when a disk taken out has left its pool or couldn't. Every action has its own event as well, such as `storage.pool.scrubbed`, and `storage.pool.disk_removal_started` when you take a disk out. With the [monitoring module](../monitoring/) on, each pool's space, health and days until it fills, and each disk's health, temperature and hours of use, are charted, and the services that keep the pools are watched.

## From the command line and the API

Every screen works through the panel's API, so the same is done with `racksail storage` commands, such as `racksail storage pool list`, and through `/api/v1/storage/...`, where `GET /api/v1/storage/inventory` lists every disk with what can be taken in and `GET /api/v1/storage/pools/{id}/folders` the folders at the top of a pool. Each change goes through the [change pipeline](../../architecture/change-pipeline/), with its preview and undo.
