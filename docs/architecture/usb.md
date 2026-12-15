# Running from a USB stick

**Proposed as decision R6 and waiting for approval. None of this is built.** The figures come from a prototype image started in virtual machines for this note. It hasn't been tried on a real stick yet.

Many home servers have no free bay for a system disk, and Unraid's owners are used to starting theirs from a stick. This gives Racksail a second, optional way to run: the whole system starts from a USB stick, copies itself into memory and runs there. The stick is written only when settings change or an update arrives. Everything that has to last lives on a pool of the server's own disks, called the data pool here.

Installing to a disk stays the normal way and doesn't change: installed servers keep their updates, paths and restarts, and the installer's tests stay as they are. What this note describes runs only on a server that started from a stick.

## What was measured

| | Measured on the prototype |
|---|---|
| Image | 500 MB, as a download too: Debian with the NAS software 409, Racksail 42, the kernel and its start files 50. 378 packages, 1.2 GB unpacked, Podman among them with 34 MB (question 1 below). It builds in about 5 minutes on four cores |
| Stick | About 1 GB with the current image and the one before it |
| Start | 7 seconds from the kernel's start until every service runs. 20 seconds from a stick that reads 30 MB a second, about what USB 2 allows |
| Memory in use, nothing turned on | 0.8 GB, of which the image takes 0.42 and Racksail's own services 0.1 |
| Memory in use as a NAS | 1.1 GB with Samba, NFS, Docker and Incus running, before any app or VM |
| Least memory | With 1 GB it starts and has nothing left. 1.5 GB is tight. 2 GB leaves about 1 GB free |
| Stick pulled out while running | Nothing stops: the panel and the services go on |
| Restart | Shares, their users and Docker are back 11 seconds after the kernel's start, set up again from the stored settings, and accounts keep their numbers |
| Update | The new image is tried once and kept when it works. A damaged one is refused and the next start uses the one before. Both pass with BIOS, UEFI and Secure Boot |
| Data pool | Works on Btrfs, ZFS and an mdadm mirror. The prototype doesn't start a mirror that lacks a disk yet, which the real one has to |
| ZFS | Its module compiles in 2 minutes and 13 seconds on four cores and takes 2 MB, 5 with ZFS's tools. Secure Boot loads it once the server's key is enrolled, which works from the stick |
| Software outside the image | MariaDB, PHP, Apache, mail and DNS (109 packages) install again from the data pool's cache in 22 seconds and take 0.4 GB of memory |

A server that runs from a stick uses about 0.45 GB more memory than an installed one, since the image stays in memory.

## The image

Debian 13 for amd64 with what the installer puts on every server, Racksail, and the software a NAS uses: Btrfs, mdadm, SnapRAID, mergerfs, cryptsetup, smartmontools and hd-idle; Samba, NFS, WebDAV, Avahi and Windows discovery; Docker; Incus with QEMU, OVMF and swtpm; Network UPS Tools, WireGuard and lm-sensors. Everything else, such as databases, PHP and mail, is installed when something needs it, as on every server.

live-build makes the system from the setup in `iso/`, with package lists of its own. Two parts of live-build don't fit, so short scripts of Racksail's own take their place:

- **live-boot**, which starts live systems, copies either the whole stick into memory, both images included, or a single file. While it looks for its stick it mounts every disk it finds, and even a read-only mount can replay a file system's journal. On a disk of an Unraid array that write would make the array's parity wrong without anyone noticing. Racksail's boot script (70 lines in the prototype) waits for the one stick it was started from and touches no other disk.
- **live-build's USB image** doesn't start on BIOS machines with GRUB, and has no room for a second image.

The system is stored in layers: Debian, Racksail, and where a server uses them ZFS and firmware. A Racksail update then writes 42 MB instead of 500.

## The stick

One FAT32 partition named `RACKSAILUSB`, so that any computer can read it, and a small one BIOS machines start from.

| Folder | Holds | Size |
|---|---|---|
| `EFI/BOOT/`, `boot/grub/` | Debian's signed shim and GRUB, the tool that enrolls Secure Boot keys, GRUB for BIOS, and which image to start | 10 MB |
| `images/<version>/` | The kernel, its start files, and the layers the image is made of with their checksums. The current image and the one before it | 50 MB each |
| `layers/` | The layers, each named after its checksum and shared by the images that use it | Debian 409 MB, Racksail 42, ZFS 5, firmware about 120 |
| `settings/` | The server's settings, and the copy before them | 20 KB each |

The settings are the server's name, network, time zone and keyboard, its administrator's login and SSH keys, its own SSH and secrets keys, and which pool holds the data. The stick is mounted only while something is written to it. Each file is written beside the old one, read back and compared before it takes its place, so a power cut or a stick pulled out too early leaves the old one.

FAT32 has no permissions: whoever holds the stick can read it, as whoever holds a server's system disk can today.

## Where data lives

The code was searched for every path it uses on the system disk, 269 of them. The rule that came out is simple: the data pool takes the system disk's place for everything but the system itself. It holds the subvolumes the installer makes on a system disk, apart from `@`, and one more for the rest of `/var`, `/home`, `/root` and `/opt`. They are mounted where they always are, so no module has to know. On a pool without subvolumes they are folders.

| Paths | What | With a stick |
|---|---|---|
| `/var/lib/racksail`, `/var/lib/racksail-agent`, `/var/lib/racksail-edge`, `/var/lib/racksail-db` and the modules' own `/var/lib/racksail-*` | The panel's database and secrets, the agent's and the edge's state, certificates, databases | Data pool |
| `/srv/racksail` | Accounts, apps, VMs, backups, uploads | Data pool |
| `/var/lib`, `/var/spool` | What services keep: Docker, Incus, Samba's users, NFS, mail, DNS zones, virus signatures, the ZFS module's signing key, timers, queues | Data pool, as whole folders, so a path nobody thought of is kept too |
| `/var/log`, `/var/cache`, `/var/tmp` | Logs, the cache of installed packages, large temporary files | Data pool |
| `/opt/racksail`, `/home`, `/root`, `/.snapshots` | Runtimes, homes, snapshots | Data pool |
| `/etc/passwd`, `shadow`, `group`, `gshadow`, `subuid`, `subgid`, `/etc/racksail`, `/etc/credstore.encrypted`, `/etc/ssh/racksail-keys` | Accounts with their numbers, certificates, sealed keys, logins' SSH keys | Kept on the data pool and put back before anything starts |
| The rest of `/etc` | Configuration Racksail writes | Written again from the stored settings at every start |
| `/usr`, `/boot`, `/var/lib/dpkg` and the few other folders that describe the installed packages | The system | The image, in memory |

Two things follow. What someone changes by hand outside the panel is gone after a restart. And the panel's database and the logs take about 1.4 GB of writes a day even on a quiet server. That would wear a stick out, and it keeps the data pool's disks awake, so the data pool should be an SSD.

## Starting

1. GRUB starts the current image, or a new one that hasn't been tried yet.
2. The boot script waits for the stick, copies the image into memory, checks it against its checksums, applies the settings and lets go of the stick.
3. The data pool is brought up and mounted, a redundant one with a disk missing too, and its folders take their places. What a newer image brings along in `/var/lib` is added once.
4. Accounts and keys are put back.
5. The agent installs the packages of enabled modules that aren't in the image from the cache on the pool.
6. The panel starts and reconciles everything, as it does at every start today, which writes every service's configuration again. After a start from the stick this first pass counts as asked for, not as drift.

The first start of a new stick has no settings. It takes an address by DHCP and shows it on the screen with a one-time code, as the installer's browser mode does. The setup wizard gets one step more: where Racksail keeps its data, on a new pool or on one that's already there.

| When | Then |
|---|---|
| The data pool isn't there | After 30 seconds the server starts without it, and a page at the panel's address, SSH and the screen say which disks are missing. It can try again, or restore a backup onto another pool. In the prototype the panel started as a new server instead, which must not happen |
| The stick is pulled out later | Everything goes on. Changes to the stick's settings and updates wait until it's back, and the panel says so |
| The stick breaks | Write a new one. It finds the data pool, which has a copy of the settings, and asks for the administrator's password |

## Updates

- **Racksail's own** work as now: in place, with the snapshot, the 15 minutes it has to prove itself and the way back, and without a restart. The new program runs from the data pool until the next start, since a second copy in memory would take 173 MB, and its layer goes onto the stick once it has proved itself.
- **Debian's** come as a new image, since what's installed in memory is gone after a restart. The panel downloads it to the data pool, checks its signature, writes it beside the current one and offers a restart, now or at a chosen time. The new image is started once. If it doesn't say within 15 minutes that it's well, the server restarts into the one before, with the panel's database as it was before the update.
- **Software outside the image** updates as on every server, and the pool's cache keeps the new version for the next start.

Automatic package upgrades stay off for what the image contains.

## ZFS

Its license keeps the compiled module from being shipped with Linux, so each server compiles its own, once per image, in a folder on the data pool that is deleted afterwards (89 MB of downloads, 0.7 GB while it builds). The module and ZFS's tools become a layer on the stick, so the data pool can be ZFS as well. With no other pool yet, the module is built in memory, which should take a server with about 4 GB.

A new image gets its module before the restart is offered. If it doesn't compile, the update waits and the panel says why. Secure Boot needs the step installed servers have: enroll the server's key once, at the screen.

## Making a stick

- **From another computer:** write `racksail-<version>-amd64-usb.img.xz` with any image writer.
- **From the installer:** a third choice beside installing and converting. It asks the same questions without the disk, and writes the stick with the answers on it.
- **From the panel:** write a second stick, or a new one for a server whose stick is getting old. Nothing ties a server to its stick, so a copy simply works.

The settings replace the mirrored system disk. The data pool always has a copy, server backups include them, and the panel gives them as a file, encrypted with the server's backup key, that a new stick takes at its first start.

## Coming from Unraid

1. On Unraid, run the commands from the [migration page](../site/src/content/docs/migration/unraid.md), stop the array and shut down.
2. Take Unraid's stick out, put Racksail's in and start. No disk is mounted.
3. Choose where Racksail's data goes: an empty disk, or a folder on the old cache pool.
4. Plug Unraid's stick into another port and run the migration, with the disks that are already there. It mounts them read-only and finds them by their serial numbers, as today.

To go back, shut down and swap the sticks. The array's disks were only read, so Unraid's parity is still right. That ends when you make the old pools writable, as the migration page describes.

## Work

| Phase | What | Where |
|---|---|---|
| 1 | The image and the stick, starting from memory, settings on the stick, data on a pool | `iso/`, `internal/system`, `internal/installer`, the agent, `modules/storage` |
| 2 | Image updates with the way back, ZFS layers | `internal/updates`, the release workflow |
| 3 | The setup step, the update screens, the page for a missing pool, settings backup, docs | `ui/`, `modules/backups`, `docs/site` |

Each phase adds start-to-finish tests beside the installer's: a first start, settings across restarts, an update and the way back, a missing pool and one short a disk, and the stick pulled out, with BIOS, UEFI and Secure Boot. The storage module also has to leave Racksail's stick and Unraid's alone, both of which it would offer as free disks today, and modules' memory requirements have to count what the image takes.

## Considered instead

- **Keeping the system's changes on the data pool** as a layer over the image. Packages would survive restarts and take no memory, but the system itself would then need the pool, and a new image under old changes breaks.
- **Keeping software outside the image ready as a layer on the pool**, instead of installing it at each start. It would save a hosting server 22 seconds and most of the 0.4 GB. The stick's layers allow it later.
- **Two raw partitions** instead of files on FAT32. No other computer could read the stick, and checksums and the second copy give the same safety.

## Open questions

Each has a suggested answer, which approving the design accepts unless someone says otherwise.

1. **Podman in the image?** The server's own apps use Docker. Podman, for accounts' containers, adds 34 MB to every stick and to every server's memory. *Suggested: leave it out, and install it when someone turns it on.*
2. **The panel's settings on the stick too?** A copy, encrypted with the server's backup key, would bring back shares, users and apps even if the data pool is lost. *Suggested: yes, at most once a day and only after a change.*
3. **How often do images come out?** *Suggested: with every Racksail release, and within a day when Debian fixes a security hole in something the image has.*
4. **Firmware that isn't free?** All of Debian's is 0.4 GB. What a server can use, for processors, network, storage, graphics and Wi-Fi, is about 120 MB. *Suggested: a second download with that part, as the ISO has two.*
5. **Is an SSD required for the data pool?** *Suggested: recommended, with a warning on hard disks, which won't sleep.*
6. **An encrypted data pool?** Its key would be on the stick or typed at every start. *Suggested: not in the first version. Other pools can be encrypted, as now.*
7. **Racksail's data on Unraid's old cache pool?** Often it's the only place. It adds one folder there, on a pool the array's parity doesn't cover, and the rest stays read-only. *Suggested: yes, after saying so.*
8. **A script for changes made by hand**, as Unraid has? *Suggested: not in the first version, and say plainly that such changes don't last.*
9. **What to ask for?** *Suggested: 2 GB of memory, 4 recommended and 8 with VMs or ZFS, a stick of 8 GB, and amd64 only at first.*
