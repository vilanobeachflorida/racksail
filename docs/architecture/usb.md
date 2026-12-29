# Running from a USB stick

**Decision R6, approved on 2026-12-15.** It's built, and tested in virtual machines with BIOS, UEFI and Secure Boot. It hasn't been tried on a real stick yet. [Run from a USB stick](../site/src/content/docs/install/usb-stick.md) is the guide for the people who use it.

Many home servers have no free bay for a system disk, and Unraid's owners are used to starting theirs from a stick. This gives Racksail a second, optional way to run: the whole system starts from a USB stick, copies itself into memory and runs there. The stick is written only when settings change or an update arrives. Everything that has to last lives on a pool of the server's own disks, called the data pool here.

Installing to a disk stays the normal way and doesn't change: installed servers keep their updates, paths and restarts, and the installer's tests stay as they are. What this note describes runs only on a server that started from a stick.

## What was measured

In virtual machines with two processors and 2 GB of memory. What says "prototype" comes from the image the design was made with.

| | Measured |
|---|---|
| Image | 598 MB to download. On the stick it takes 626: Debian with the NAS software 497, Racksail 42, the kernel and its start files 70, the kernel's headers 17. It builds in about 8 minutes |
| Image with non-free firmware | 739 MB to download: one more layer of 128 MB, and larger start files. It takes 0.15 GB more memory |
| Stick | About 1.1 GB with the current image and the one before it |
| Start | 11 to 15 seconds from the kernel's start until every service runs. With the prototype, 20 seconds from a stick that reads 30 MB a second, about what USB 2 allows |
| Memory in use, nothing turned on | 0.85 GB, of which the image takes 0.45. It leaves 1.1 of 2 GB |
| Memory in use as a NAS | 1.1 GB with Samba, NFS, Docker and Incus running, before any app or VM (prototype) |
| Least memory | With 1 GB it starts and has nothing left. 1.5 GB is tight (prototype) |
| Data moved to a pool | About a minute on Btrfs, the restart included |
| Stick pulled out while running | Nothing stops, and the stick gets what it missed within seconds of coming back |
| Restart | The panel answers with everything set up after 28 to 40 seconds |
| Update | 2 minutes and 44 seconds with the restart and the new image's proof. One that doesn't work is gone again after about 2 minutes, and going back takes 40 seconds |
| Pool missing | Starting without it, waiting, and starting again once its disks are back take two and a half minutes in all. A mirror that lacks one disk starts without it |
| ZFS | Compiles in about 4 minutes, in 6 minutes and 45 seconds with the server's data on a ZFS pool, and takes up to 1 GB of memory with the cache of the files it reads. The layer is 5 MB |
| Software outside the image | MariaDB, PHP, Apache, mail and DNS (109 packages) install again from the data pool's cache in 22 seconds and take 0.4 GB of memory (prototype) |

A server that runs from a stick uses about half a gigabyte more memory than an installed one, and 0.65 GB with the firmware image, since the image stays in memory.

## The image

Debian 13 for amd64 with what the installer puts on every server, Racksail, and the software a NAS uses: Btrfs, mdadm, SnapRAID, mergerfs, cryptsetup, smartmontools and hd-idle; Samba, NFS, WebDAV, Avahi and Windows discovery; Docker; Incus with QEMU, OVMF and swtpm; Network UPS Tools, WireGuard and lm-sensors. Everything else, such as databases, PHP and mail, is installed when something needs it, as on every server.

live-build makes the system from `iso/usb/`, with package lists of its own. Two parts of live-build don't fit, so Racksail's own take their place:

- **live-boot**, which starts live systems, copies either the whole stick into memory, both images included, or a single file. While it looks for its stick it mounts every disk it finds, and even a read-only mount can replay a file system's journal. On a disk of an Unraid array that write would make the array's parity wrong without anyone noticing. Racksail's boot script waits for the one stick it was started from and touches no other disk. For the same reason the image tells mdadm to assemble nothing by itself: the server starts the arrays it knows by name.
- **live-build's USB image** doesn't start on BIOS machines with GRUB, and has no room for a second image. `racksail usb stick` makes the stick instead.

The system is stored in layers: Debian, Racksail, and where a server uses them firmware and ZFS. An update then downloads and writes only the layers that changed, which for Racksail alone is 42 MB.

The image with Debian's non-free firmware is a second download, made by the same build over the same Debian layer. It has what a server can use, for processors, network cards, storage controllers and graphics. Wi-Fi is left out, since Racksail can't set it up, and so is the firmware of Netronome's network cards, which are rare and take 147 MB.

## The stick

One FAT32 partition named `RACKSAILUSB`, so that any computer can read it, and a small one BIOS machines start from.

| Folder | Holds | Size |
|---|---|---|
| `EFI/BOOT/`, `boot/grub/` | Debian's signed shim and GRUB, the tool that enrolls Secure Boot keys, GRUB for BIOS, and which image to start. `local.cfg` is for settings of the administrator's own, such as a serial console | 10 MB |
| `images/<version>/` | The kernel, its start files, its headers, and the layers the image is made of with their checksums. The current image and the one before it | 67 MB each |
| `layers/` | The layers, each named after its checksum and shared by the images that use it | Debian 422 MB, Racksail 42, ZFS 5, firmware 110 |
| `settings/` | The server's settings, and the copy before them. Encrypted copies of the panel's settings | 20 KB each, and the size of the panel's database |

The settings are what the server has to know before its data is there, or without it:

- its name and machine ID, network, time zone, keyboard and language,
- its SSH keys and the SSH server's settings, the firewall's rules, the panel's certificate and `racksail.toml` (the authority that signed the certificate stays with the data, among the panel's secrets),
- its administrator's login, with the SSH keys that may use it,
- which pool holds the data, with the numbers that identify it and its disks.

The secrets' key isn't among them. It's only in the encrypted copies of the panel's settings, so what's on the stick opens none of the panel's secrets.

The stick is mounted only while something is written to it. Each file is written beside the old one, read back and compared before it takes its place, so a power cut or a stick pulled out too early leaves the old one. With the stick away, changes wait and are written as soon as it's back.

FAT32 has no permissions: whoever holds the stick can read it, as whoever holds a server's system disk can today.

## Where data lives

The code was searched for every path it uses on the system disk, 269 of them. The rule that came out is simple: the data pool takes the system disk's place for everything but the system itself. Its folder `.racksail` has one folder for each of those below, which on Btrfs is a subvolume and can have snapshots of its own. They are mounted where they always are, so no module has to know.

| Paths | What | With a stick |
|---|---|---|
| `/var/lib/racksail`, `/var/lib/racksail-agent`, `/var/lib/racksail-edge`, `/var/lib/racksail-db` and the modules' own `/var/lib/racksail-*` | The panel's database and secrets, the agent's and the edge's state, certificates, databases | Data pool |
| `/srv/racksail` | Accounts, apps, VMs, backups, uploads | Data pool |
| `/var/lib`, `/var/spool` | What services keep: Docker, Incus, Samba's users, NFS, mail, DNS zones, virus signatures, the ZFS module's signing key, timers, queues | Data pool, as whole folders, so a path nobody thought of is kept too |
| `/var/log`, `/var/cache`, `/var/tmp` | Logs, the cache of installed packages, large temporary files | Data pool |
| `/opt/racksail`, `/home`, `/root`, `/.snapshots` | Runtimes, homes, snapshots | Data pool |
| `/etc/racksail`, `/etc/credstore.encrypted`, `/etc/ssh/racksail-keys` | Certificates, sealed keys, logins' SSH keys | Data pool |
| `/etc/passwd`, `shadow`, `group`, `gshadow`, `subuid`, `subgid` | Accounts with their numbers | Kept on the data pool and put back before anything starts |
| The rest of `/etc` | Configuration Racksail writes | Written again from the stored settings at every start |
| `/usr`, `/boot`, `/var/lib/dpkg` and the few other folders that describe the installed packages | The system | The image, in memory |

Three things follow. What someone changes by hand outside the panel is gone after a restart, unless it's one of the settings the stick keeps. The panel's database and the logs take about 1.4 GB of writes a day even on a quiet server, which would wear a stick out, and which keeps the data pool's disks awake, so the data pool should be an SSD. And a pool that isn't there must not be written to in memory, so an almost empty file system covers the folder the pools are mounted in, and such writes fail at once.

The pool has a place in `/mnt/racksail` as well, like any other, where apps, shares and backups use it. The server's own folder must not be within reach there: an app that was given the whole pool runs as root in its container and could read the panel's secrets or change programs that root runs, and a path through the pool would get around the agent's rules for the places the folders are mounted in. So the agent covers the folder there with an empty file system, right after it puts the pool in its place (`bindDataPool`), and when it can't, the pool doesn't show at all. Its own operations refuse such a folder on any pool, one that was set aside or that a snapshot holds included (`agent.ServersData`), and on ZFS, where the data is a dataset no mount shows, the operations on datasets refuse that one. A backup of the whole pool leaves the folder out, and a restore puts nothing of it back (`agent.ServersFolders`).

The data can be on any pool whose file system is whole by itself: Btrfs, ZFS, an mdadm array, or a single disk, such as Unraid's old cache. A pool that joins several disks with mergerfs doesn't qualify, nor does an encrypted one. Taken in from Unraid, the pool stays read-only for everything but the server's own folder.

## Starting

1. GRUB starts the current image, or once a new one that hasn't been tried yet. For three seconds it shows a menu with the image before as well. It tells the kernel to keep SATA links awake, since Debian's lets them sleep, and then empty ports are off and a disk connected later isn't noticed.
2. The boot script waits for the stick, copies the image into memory, checks each layer against its checksum, applies the newest settings that are whole and lets go of the stick.
3. Before any other service, `racksail usb start` brings the data pool up, a redundant one with a disk missing too, and its folders take their places. What a newer image brings along in `/var/lib` is added once. Then the accounts are put back.
4. The panel starts and sets everything up again in turns: the other pools, what joins them, the packages of enabled modules that aren't in the image, from the cache on the pool, and then every service's configuration. It opens once the pools are back, or after a minute without them. After a start from the stick all of this counts as asked for, not as drift.

The first start of a new stick has no settings. It takes an address by DHCP and shows it on the screen with a one-time code, as the installer's browser mode does. The setup wizard gets one step more, **Data**: a new server's pool, on new disks or one that's already there; a server whose stick broke; or one whose data is lost, from a copy of the panel's settings. Until the data has a pool the server runs in memory alone, and the panel says on every screen that it keeps nothing.

| When | Then |
|---|---|
| The data pool isn't there | After a while the server starts without it and waits. A page at the panel's address, SSH and the screen say which disks are missing. Once they are back, the server restarts by itself, or as soon as its stick is plugged in, which it couldn't start without. With the code on the screen it can also start over without the pool, as a new server that keeps its name, network and login. It never comes up as a new server by itself |
| The stick is pulled out later | Everything goes on. Changes to the stick's settings and updates wait until it's back, and the panel says so |
| The stick breaks | A spare one starts the server as it was. A new one takes the data pool in, which has a copy of the settings, and brings the server back. That needs no password of the old server: whoever can do it has its disks already |
| The data pool is lost | A new stick, or the old one, brings the panel's settings back from a copy with the backup key. All but the pools waits until one of them is chosen for the data, since apps and their data would fill the memory |

## Updates

**Racksail's own** work as now: in place, with the snapshot, the 15 minutes it has to prove itself and the way back, and without a restart. The new program runs from the data pool until the next start, since a second copy in memory would take 173 MB, and its layer goes onto the stick once it has proved itself.

**Debian's** come as a new image, since what's installed in memory is gone after a restart. The server looks for one every day, downloads the files the stick lacks to the data pool, checks their signature and writes them beside the current image. The panel then offers a restart, now or at the time set for restarts. With automatic updates on, both happen by themselves, and an image only brings a new Racksail if people let those install by themselves too.

The new image is started once and has 15 minutes to prove itself:

- the panel is healthy,
- everything is set up again, or 8 minutes have passed since the start, since an app that doesn't start may have nothing to do with the image,
- a network card has a link and an address, since someone who can't reach the server can't send it back either.

If it doesn't, the server restarts into the image before, with the panel's database as it was before the update, and doesn't try that image again by itself. The same happens when the new one doesn't start at all. An image someone picks in GRUB's menu runs until the next restart, or stays when they say so in the panel.

**Software outside the image** updates as on every server, and the pool's cache keeps the new version for the next start. Automatic package upgrades stay off for what the image contains, and a server on a stick never upgrades to Debian's next release in place: that comes as an image too.

### Where images come from

Each release has both images to download, and their files by checksum, which servers update from. If the images fail to build, the release goes out without them, so installed servers never wait for an image. Before anything is published, a test server on a stick with the newest images of an earlier release has to find the signed files by itself, install them, go back and install them again. Once a day the workflow compares the Debian source packages the newest stable and beta images were made from with Debian's security updates. When one of them has a newer version there, it makes the images again with the same Racksail, updates a test server from the last one to the new one, and publishes a release of its own, tagged such as `v1.2.3+20261222`. Installed servers pass those over.

Every server finds updates in GitHub's list of the newest hundred releases, which describes each file of each release, so USB images must not swell it. Only the two newest image releases stay, of the newest stable version and of a newer beta. An image's parts come without signatures of their own, because its signed description has their checksums. Servers read the list in pages, so a long one doesn't keep them from updates.

## ZFS

Its license keeps the compiled module from being shipped with Linux, so each server compiles its own, once per Debian system, in a folder on the data pool that is deleted afterwards. With no pool yet, it's built in memory, which needs 1.7 GB free: a server with 2 GB can't, one with 4 GB can. Debian's servers soon have only the headers of newer kernels, so every image brings its kernel's along, on the stick and not in memory.

The module and ZFS's tools become a layer on the stick, so the data pool can be ZFS as well. A new image gets its own before the restart is offered. If it doesn't compile, the update waits and the panel says why. An image that only has a newer Racksail uses the layer there is. On a new stick, which has none, the panel finds ZFS pools by what their disks say of themselves, so that a server can take in the one its data is on. For a pool with none of its disks there, nothing is compiled.

Secure Boot needs the step installed servers have: enroll the server's key once, at the screen. The key is on the data pool. Only a server that compiled ZFS before it had one has it on the stick as well, in the layer.

ZFS would use all but a gigabyte of the memory as its cache, so on these servers it gets half.

## Making a stick

- **From another computer:** write `racksail-<version>-amd64-usb.img.xz` with any image writer.
- **From the panel:** write a second stick. Nothing ties a server to its stick, so the spare simply works, and what changed since it was made is on the data pool. It has to be made again after Racksail was updated, since an older one can't use the newer one's database, and after the data moved to another pool.
- **From the installer,** with the answers on the stick: not built.

The settings replace the mirrored system disk. The data pool always has a copy, server backups include them, and once a day after a change the stick gets a copy of the panel's settings, encrypted with the server's backup key, which the panel also gives as a file.

## Coming from Unraid

1. On Unraid, run the commands from the [migration page](../site/src/content/docs/migration/unraid.md), stop the array and shut down.
2. Take Unraid's stick out, put Racksail's in and start. No disk is mounted.
3. Choose where Racksail's data goes: an empty disk, or a folder on the old cache pool, which is taken in read-only for it.
4. Plug Unraid's stick into another port, mount it and run the migration, with the disks that are already there. It mounts them read-only and finds them by their serial numbers, as today. The cache pool is a pool of the server's by then, and the migration uses it as it is.

To go back, shut down and swap the sticks. The array's disks were only read, so Unraid's parity is still right. That ends when you make the old pools writable, as the migration page describes.

## Where the code is

| What | Where |
|---|---|
| The image and how it starts | `iso/usb/` |
| The stick, the start, the settings, the images and ZFS | `internal/usb/` |
| What the panel asks of the server | `internal/agent/ops_usb*.go` |
| The panel's side: data, login, images, copies, spare sticks | `internal/stick/`, `internal/updates/` |
| The page for a missing pool | `internal/installer/waiting/` |
| The screens | `ui/src/app/stick/` |
| Making and publishing images | `.github/workflows/usb.yml` and `release.yml`, `packaging/release/` |
| Tests from start to finish | `test/qemu/`, described in [its readme](../../test/README.md#running-from-a-usb-stick) |

## Considered instead

- **Keeping the system's changes on the data pool** as a layer over the image. Packages would survive restarts and take no memory, but the system itself would then need the pool, and a new image under old changes breaks.
- **Keeping software outside the image ready as a layer on the pool**, instead of installing it at each start. It would save a hosting server 22 seconds and most of the 0.4 GB. The stick's layers allow it later.
- **Two raw partitions** instead of files on FAT32. No other computer could read the stick, and checksums and the second copy give the same safety.

## Settled with the approval

1. **Podman isn't in the image.** The server's own apps use Docker. Podman, for accounts' containers, would add 34 MB to every stick and to every server's memory, so it's installed when someone turns it on.
2. **The panel's settings are on the stick too**, as a copy encrypted with the server's backup key, at most once a day and only after a change. It brings back shares, users and apps even if the data pool is lost.
3. **Images come out with every Racksail release**, and within a day when Debian fixes a security hole in something the image has.
4. **Firmware that isn't free is a second download**, as the ISO has two. It holds what a server can use, about 110 MB of the 0.4 GB Debian has.
5. **An SSD is recommended for the data pool**, with a warning on hard disks, which won't sleep.
6. **The data pool isn't encrypted in the first version**, since its key would be on the stick or typed at every start. Other pools can be, as now.
7. **Racksail's data can go on Unraid's old cache pool**, after saying so, since often it's the only place. It adds one folder there, on a pool the array's parity doesn't cover, and the rest stays read-only.
8. **There's no script for changes made by hand** in the first version, and the docs say plainly that such changes don't last.
9. **A server needs 2 GB of memory**, 4 recommended and 8 with VMs or ZFS, and a stick of 8 GB. Images are for amd64 only at first.

## What changed while building

- **The secrets' key stays off the stick.** The design had it among the settings there. Whoever found a stick could then have opened the panel's secrets with a copy of its database.
- **Bringing a server back asks for no password.** The design asked for the administrator's. It would have protected nothing, since the server's disks have to be there, and whoever has them can read them.
- **The firmware image has no Wi-Fi.** The design named it, but Racksail has no way to set it up.
- **The installer writes no stick.** The design had it as a third choice beside installing and converting.

## Not supported yet

- Joining a cluster from a stick.
- An encrypted data pool, and images for arm64.
- Moving between a stick and a system disk other than by restoring a backup of the server.
- Turning ZFS off again: its layer stays on the stick.
