---
title: "From Unraid"
description: "Bring shares, containers and virtual machines over from an Unraid server."
---

Racksail brings an Unraid server's shares, Docker containers and virtual machines over in one of two ways. Its disks can move into this server, which either keeps them with their files, the array's data disks becoming a pool of this server's, its cache pools coming with them and everything else coming over on top of them, or copies their files onto its own pools and lets the disks go. Nothing on the old disks is written while the migration reads them, and the old parity disk is never touched, so the old server can be put back together until the new parity checks out. Or the old server keeps its disks and runs on, and the files are copied over the network. See [Moving to Racksail](../overview/) for the steps every migration goes through.

The server Unraid runs on can also become the Racksail server itself: [start it from another USB stick](#on-the-old-server-from-a-usb-stick), with its disks where they are.

Turn on [Storage](../../modules/storage/) for the disks, [Shares](../../modules/shares/) for the shares and their users, [Containers](../../modules/containers/) for the Docker containers and [Virtual machines](../../modules/vms/) for the VMs before you scan. The plan says which of them are still off.

## Read the server

Choose **Unraid** when you start the migration, then how Racksail reads the server:

- **Over SSH, while it runs, its disks staying in it.** Give its address and sign in as `root`, with root's password or a key in root's `authorized_keys`. Racksail reads the flash drive under `/boot/config`, the disk assignments Unraid keeps in `/var/local/emhttp/disks.ini`, its list of every share in `/var/local/emhttp/shares.ini` and the folders at the top of `/mnt/user`, the VM definitions in `/etc/libvirt/qemu` and which containers Docker has in `/var/lib/docker/containers`, and measures with `du` the shares, the apps' folders and the VMs' disk images, with programs that only read. Unraid makes a share of every folder at the top of a disk or pool, but writes a file of the share's to `/boot/config/shares` only once someone saves its settings, so the list and the folders find the shares that have none, such as a folder Docker or a plugin made. The plan says what the copies bring from those sizes, and the copies check this server has room for it before they start. A share `du` can't measure in time with the others is measured on its own, so it leaves only itself unmeasured. What `du` can't measure the plan lists: a share it can't finish in the ten minutes a command has, as one of millions of files, or every share while the array is stopped, so start the array and scan again, which also lists the shares, as a stopped array has none. The room for what has no size can't be checked before the copies start, but each copy stops before it would fill this server's disk. Copying the data then reads the files over the network with rsync, from where Unraid serves them: each share from `/mnt/user`, with whatever of it is still on a cache pool, and the containers' and VMs' files from the paths they use. Files that come over as an app's data or a VM's disk aren't copied again with their share. The old server keeps running until you switch; stop its containers and VMs before the last copy, so their files don't change while they are read. The form doesn't ask about the old disks, the new parity or an encryption key, which only matter when the disks move.
- **From its flash drive, its disks moved into this server.** Plug the flash drive into this server and mount it read-only below `/mnt` or `/media`, or copy what is on it into a directory there, and give that directory. The flash drive holds the shares, users, network settings, Docker templates and plugins, but Unraid keeps the disk assignments in a file of its own format, so copy what the migration needs onto the flash drive first, on the old server while it still runs:

```sh
mkdir -p /boot/racksail/qemu
cp /var/local/emhttp/disks.ini /boot/racksail/disks.ini
cp /var/local/emhttp/shares.ini /boot/racksail/shares.ini
cp /etc/libvirt/qemu/*.xml /boot/racksail/qemu/
docker ps -a --format '{{.Names}}' > /boot/racksail/containers.txt
```

`disks.ini` says which disk is in which slot; without it the scan stops and says so. `shares.ini` lists every share the server has, with the array started, those whose settings were never saved among them, which have no file in `config/shares`. The VM definitions are only in `/etc/libvirt/qemu` while the VM service runs. `containers.txt` names the containers Docker has, so the templates of containers removed from the server stay behind; a list written while Docker was stopped names none, and the disks then say which still have data.

The first scan reads the flash drive alone. **Copy the data** takes the disks in and reads the old server once more with them here, since only they say which shares have no settings of their own, where each app's folder and each VM's disk image is, how large the images are, and which shares have files in more than one place. So read the plan again after it, before you import: the VMs have joined what comes over, and one whose disk image isn't on the old disks stays behind, which the plan says. A disk or pool mounted here that can't be read, or where nothing is mounted because its disk didn't mount, tells nothing of what is on it: the copies go on without its listing, the shares come over where their settings keep them, and the plan names it and says why, so check it and copy again. One that is mounted and empty, such as a data disk newly added to the array, holds no share, and is taken as it is.

A plan read over SSH copies the files, and says so. To move the disks instead, shut the server down once you have copied those files onto its flash drive, move the disks and the flash drive into this server, and start a migration that reads the flash drive.

### A server that no longer starts

A server that doesn't start has no `disks.ini` to copy. Unraid also keeps the assignments in `config/super.dat` on the flash drive, but in a binary format of its own that it doesn't document and that changes between versions, so Racksail doesn't guess at them from it, which could take a parity disk for a data disk. Write `racksail/disks.ini` on its flash drive yourself instead, with a section for each disk of the array and the cache pools:

```ini
["parity"]
name="parity"
type="Parity"
id="WDC_WD80EFAX-68KNBN0_VAJPAR01"
size="7814026532"
["disk1"]
name="disk1"
type="Data"
id="WDC_WD80EFAX-68KNBN0_VAJDAT01"
size="7814026532"
fsType="xfs"
["cache"]
name="cache"
type="Cache"
id="Samsung_SSD_970_EVO_Plus_1TB_S4EWNX0CACHE1"
size="976762552"
```

- `name` is the disk's slot: `parity` or `parity2`, `disk1` and on, or the pool's name for a pool's first disk, such as `cache`, with a number after it for each further disk, such as `cache2`.
- `type` is `Parity`, `Data`, or `Cache` for a disk of any pool.
- `id` ends with the disk's serial number after the last underscore, and the serial number is how the disk is found here; the model before it is only for you. Once the disks are plugged into this server, `ls /dev/disk/by-id` lists both.
- `size` is the disk's size in KiB: `lsblk -b` gives it in bytes, so divide by 1024. A data disk without a size stays behind.
- `fsType` is `xfs`, `btrfs` or `zfs`, with `luks:` in front for an encrypted disk, such as `luks:xfs`, and `lsblk -f` shows each disk's. Without it, a data disk's comes from `config/disk.cfg` on the flash drive and a pool's from its file in `config/pools`.

The slots of the data disks only matter for paths that name a disk, such as `/mnt/disk2/backups`, and for the file systems `config/disk.cfg` gives by slot. If you no longer know which data disk was which, give each its `fsType`; the files reached through shares come over whatever order you choose. A parity disk is the one with no file system. Such a server's VM definitions are in its libvirt image on the `system` share, which Unraid only opens while the VM service runs, so make its VMs again here, from the [Virtual machines](../../modules/vms/) module's import of their XML if you kept a copy. Without `containers.txt`, the old disks tell which of the templates' containers still have data, so leave out the others the server no longer ran.

## The old disks

When the migration reads the flash drive, **The old disks** says what becomes of the disks moved in:

- **Keep them, with their files**, the default: the array and each cache pool become pools of this server's, taken in by the storage module as [Take in disks](../../modules/storage/) does. Each disk is found by its serial number and mounted read-only with the file system it has, XFS, Btrfs or ZFS, and the array's data disks are pooled into one place, as `/mnt/user` was. The shares' and containers' files stay where they are and are used there, without being copied. The VMs' disk images are copied into the VMs.
- **Copy their files onto this server's pools**: the disks are mounted read-only for the migration alone, everything is copied onto this server's own pools, and the disks are let go when the migration finishes, as they were. No new parity is built, so the disks named for it aren't used.

A disk or cache pool with ZFS needs ZFS, which is optional: allow it in **Settings → Storage** before you import, as [ZFS](../../modules/storage/#zfs) explains. Its pools are found before ZFS is installed, and taking them in installs it: on a server installed to a disk, from Debian's `contrib`, which the storage module turns on for ZFS alone, with the kernel's headers its module is compiled against, which takes a few minutes. With Secure Boot on, they come in once the module's key is enrolled and the server restarted. A pool TrueNAS made is taken in the same way, with [Take in disks](../../modules/storage/#taking-in-existing-disks).

Kept, the pools stay read-only until you make each one writable on its page in **Storage** once the migration has finished. That builds the new parity, and the apps and shares that use the pool stop for a few seconds. Until then:

- The shares taken in place are read-only, with **Read-only** on in their settings. Turn it off for each share people write to once its pool is writable.
- The apps whose data stays on the old disks come over stopped, since they can't write their settings there. Start them once their pool is writable.
- A share Macs back up to with Time Machine can't be read-only, so Time Machine stays off until you turn **Read-only** off. Then turn Time Machine on.

Disks Unraid encrypted are opened with **Encryption key**: the passphrase the old server asked for when the array started, or the key file it was given. The key is kept as the migration's secret, then as the pool's.

### Parity

The old parity disks never join the pool: Racksail builds new parity with SnapRAID on the disks you name in **Disks for the new parity**, by their serial numbers separated by commas, up to six. Each has to be empty and at least as large as the largest data disk, larger still when that disk is nearly full, as [Parity pools](../../modules/storage/#parity-pools) explains, and none may be one of the old server's disks: the scan refuses a serial number of the old array or a cache pool. With no disk named, the array comes over without parity, and you can add a parity disk to the pool later.

Parity is built when you make the pool writable on its page in **Storage**, once the migration has finished, and it takes hours. Leave the old parity disk as it is, unplugged or unused, until the new parity has been built and a check of it passes: until then it still protects the old array, which you can put back into the Unraid server as it was. Once the check passes, the old parity disk is yours to wipe or add to a pool.

The scan refuses to move an array whose data disk is disabled, missing or emulated: its files are only in the old parity, which doesn't come over. Rebuild or replace the disk on the Unraid server first, then scan again. Read over SSH, the running server serves such a disk's files from parity, so they are copied like the rest.

## Before you move the disks

- **Run the mover, with Docker and the VMs stopped.** Turn both off in Unraid's settings first, since the mover leaves files in use where they are. A share whose new files go to its primary pool first, set to **Yes**, keeps them there until the mover moves them to its secondary storage: the array, or the second pool Unraid 7 lets a share name instead, as on a server with no array. A share set to **Prefer** is kept on its pool, and what didn't fit there is on the secondary storage until the mover moves it back. Only one place's files come over for each such share, so the plan names them: run the mover on the old server and wait for it to finish, or what it would have moved stays behind, with any app's data among it. Once the copy has taken the disks in, the plan says which shares really have files in more than one place, and which apps' data is. Nothing is imported yet then, and nothing was written to the disks, so the old server can still be started with them to run its mover again.
- **Stop the array**, then shut the server down, and move the disks, the cache pools' too, and the flash drive into this server. Their slots don't matter: each disk is found by its serial number. Stopping the array unmounts the disks cleanly. A disk that wasn't, as after a crash or a power cut, has changes left in its journal, which are made when the disk is first mounted, here as on Unraid. That writes to the disk, so the old parity no longer fits it, and Unraid has to check its parity and correct it if the disks go back. If the old server crashed and still starts, start it once more and stop its array instead.

## On the old server, from a USB stick

Racksail can [run from a USB stick](../../install/usb-stick/) as Unraid does, so the old server can become the new one without a system disk. Unraid's own stick stays as it is, and is the way back.

1. On Unraid, run the commands from [Read the server](#read-the-server) that copy what the migration needs onto its flash drive, [run the mover](#before-you-move-the-disks), stop the array and shut the server down.
2. [Write a stick](../../install/usb-stick/#write-the-stick) with Racksail, take Unraid's out, and start the server from Racksail's. It touches none of the disks until you choose one. If you never tested the server's memory, [do that first](../../install/usb-stick/#test-the-memory), from the stick's own menu.
3. In the setup wizard's **Data** step, choose where the server keeps its own data: a pool on an empty disk, or the old cache pool. Take that in with **Take in a pool**. It stays read-only and gets one folder more, `.racksail`, for the server's data. A cache pool with ZFS needs [ZFS](../../install/usb-stick/#zfs) allowed first, and a server with 4 GB of memory to compile it.
4. Give the server a login in the same step, since mounting Unraid's stick needs SSH.
5. Choose the **Home server** profile in the wizard's next step, which turns on what shares, apps and VMs need. Then turn on **Migration** in **Settings → Modules**.
6. Plug Unraid's stick into another port, sign in over SSH with that login and mount the stick read-only:

```sh
sudo mkdir -p /mnt/unraid
sudo mount -o ro /dev/disk/by-label/UNRAID /mnt/unraid
```

7. If VMs come over, have Racksail configure the server's network card first, with **Configure** beside it on the **Network** page, so they [stay on the LAN](#virtual-machines).
8. Start a migration from **Unraid**, have it read the flash drive at `/mnt/unraid`, and go on as if the disks had been moved here. It uses the cache pool as the pool it already is. A restart forgets the mount, so run both commands again if you scan or copy again after one.

To go back, shut the server down and swap the sticks. As long as the array is read-only, nothing at all is written to its disks, so Unraid's parity still fits them. That ends once you make the array writable: Unraid still starts with the disks then, but has to check its parity with **Write corrections to parity** on.

To run the apps here before you decide, keep the array out of it: on Unraid, set the **Mover action** of the `appdata` share to move its files from the array to the cache pool, and run the mover with Docker stopped. Here, make only the cache pool writable and start the apps, which read the array's shares meanwhile and can't write to them. Back on Unraid, they go on with what they wrote here.

## What comes over

| On Unraid | Here |
|---|---|
| The array's data disks | A parity pool of the same disks, with their files, and SnapRAID parity on the disks you chose |
| Cache pools | Pools of the same disks and file system, Btrfs, ZFS or XFS |
| Shares | Shares on the pool they lived on, reached over SMB. A public or secure share lets guests read, a secure share lets its write list write, and a private share lets in only the users it names. A share Unraid didn't export over SMB lets nobody in, guests and the users it names alike, until you give people access on its page. A share whose settings were never saved comes over with Unraid's defaults, which since Unraid 6.10 don't export it over SMB, so it lets nobody in either |
| Users | Share users, with read or write access to each share as its secure or private settings gave them |
| Docker containers | Apps from their templates in `/boot/config/plugins/dockerMan/templates-user`, each read whole by the [Containers](../../modules/containers/) module: the image, ports, paths, variables, labels, devices, privileges, network and the extra `docker run` parameters apps here have settings for, with the appdata folders as the apps' data and masked variables as secret ones |
| Virtual machines | Machines from their libvirt definitions, read by the [Virtual machines](../../modules/vms/) module's import: CPUs, memory, firmware with Secure Boot and the TPM, network cards and disk images. They come over stopped |

With the disks moved in and kept, each share's folder becomes the share's volume where it is on the pool; a share with folders on more than one pool comes from where its settings keep it, when it has one there, and the plan lists the others. Copied, from the disks or over the network, the shares' files go on this server's own pools instead, and the array and cache pools don't come over as pools. A share whose name has spaces, such as `TV Shows`, gets dashes for them, `TV-Shows`, while its folder keeps its name. An app's path that is a whole share becomes that share, and one below `appdata` the app's data; the `appdata` folder itself, as a backup app mounts it, is the `appdata` share, so the other apps' data isn't copied again as that app's. A path to a folder in another share, such as `media/Movies` for a media server, becomes that folder of the share here. When the folder isn't on the disk or pool the share's files come from, the app comes over without it, and the migration's page says so, for you to choose one on the app's page. A VM's disk images come with it when they are in a share or on a pool or array disk.

### Containers

- **Ports.** An app's ports are published for this server alone at first, where the old server published them on its network: open the ports others reach on each app's page. An app that publishes a port this server's own services may use, such as 53, 80 or 443, may not start until you give it another one.
- **Addresses on the LAN.** A container Unraid gave an address of its own on `br0` or another LAN interface joins a container network with addresses on the LAN here, at the same address when it is in that network's subnet, and at its IPv6 address too when Unraid gave it one and that is in the network's IPv6 range. Make that network in **Containers** before the import: a macvlan network on this server's LAN interface, for which the plan gives the old network's subnet and gateway. Without one, the app comes over stopped and reached by no port until you put it on one.
- **VPN tunnels.** A container Unraid's WireGuard sent through one of its tunnels, on a network such as `wg0`, comes over stopped and reached by no port: the tunnel stays with the old server, and on the bridge here its traffic would leave through this server's own connection instead. Start it on its page if its traffic may leave that way, or, to keep it in a tunnel, run it in a stack behind a VPN container, on whose network it runs with `network_mode: service:`, as [Containers](../../modules/containers/) describes.
- **Tailnets.** A container Unraid's Tailscale integration joined to your tailnet comes over reached like this server's other apps, since the integration stays with the old server, and the plan says so with its name on the tailnet. To keep it on your tailnet, run it in a stack beside a Tailscale container.
- **Networks of their own.** Containers on a Docker network made on the old server, such as one for a reverse proxy and the apps behind it, come over on a bridge network of that name, made for them, where they reach each other by their old names. A container that ran in another container's network comes over stopped, until you give it a network of its own. One that its template's `ExtraNetworks` also joined to further networks comes over on its own network alone, since an app here joins one, and the plan names the others: check that the apps it shared them with still reach it.
- **Privileges.** A container that runs privileged, has capabilities that give it much of the server, uses the server's own network or controls Docker through its socket comes over the same way, and the plan names each one, with that risk accepted for it. The socket is this server's container engine's, through which it reaches every container.
- **Removed containers.** The flash drive also keeps the templates of containers removed from the old server, among the previous apps of Community Applications. Read over SSH, the templates of containers Docker no longer has stay behind. Read from the flash drive, so do those `racksail/containers.txt` doesn't name. Without that file, those whose data folders are gone from the old disks stay behind once the copy has taken the disks in, and the plan names the ones nothing tells about: leave out those the old server no longer ran.

### Virtual machines

- **Cards on the LAN.** A VM's card on `br0`, or another of the old server's bridges, goes on this server's local network through a bridge of the interface this server reaches it through, which Racksail can only make once it configures that interface. Until then the plan says which VMs come over behind NAT instead, with each card keeping its name and MAC address, and the **Copies** tab says which cards did. To keep them on the LAN, take the interface over with **Configure** on the **Network** page before you import; otherwise do it afterwards and switch the cards back to **LAN** on each VM's page.

## What stays behind

The plan lists each of these, with what to do instead:

- **Passwords.** Unraid keeps users' passwords only as Samba's hashes, so share users come over turned off: on the **Share users** page, set a password for each and turn them on.
- **NFS.** An NFS export names the machines it lets in by their addresses, so shares are reached over SMB alone at first: turn NFS on on a share's page, naming this network's machines.
- **Write access for guests.** Guests could change a public share's files on Unraid, and here they only read them, until you give its users write access or let guests write on its page.
- **Plugins.** They change Unraid itself, so none comes over. Look in the catalog for an app that does what a plugin did.
- **PCIe ACS override and vfio-pci bindings.** This server doesn't override ACS, so a VM gets only devices that are in an IOMMU group of their own here. Pass devices through from the VM's page.
- **The old server's devices.** GPUs and USB devices passed through to VMs belong to the old server, and so do the images in a VM's CD drives: give the VMs this server's on their pages. A container given a device such as `/dev/dri` gets this server's device of that name, where apps here may have it. A container given an NVIDIA GPU gets none, since GPUs here are Intel's and AMD's.
- **Extra `docker run` parameters** that apps here have no setting for, such as `--log-opt`, `--mac-address`, `--sysctl` or `--security-opt`. The plan lists them for each app: set what they did on its page.
- **A VM's TPM and UEFI settings.** Unraid keeps them in its libvirt image, so a VM comes over with new ones. A Windows disk BitLocker encrypts asks for its recovery key when it first starts here, so have the key at hand, and a system that boots from a UEFI entry of its own needs that entry made again.
- **A VM's console password.** The password of a VM's graphical console stays with the old server: here the VM's screen opens from its page.
- **Files on a pool that stays behind.** When a pool can't come over, such as one none of whose disks can, a share kept on that pool alone comes over empty, a share that prefers it brings only what overflowed onto its secondary storage, the array or a second pool, and a share whose new files land on it first brings only what the mover already moved on. A share whose files the mover moves on to a second pool that stays behind brings only what is still on its first. Read over SSH, the server serves each share whole.
- **Files at the top of a disk.** Unraid makes a share of each folder at the top of a disk or pool, so a file beside those folders is in no share. The plan names such files, and they stay where they are.
- **Owners this server keeps for itself.** Copies, from the disks or over the network, give the apps' data the owners it has on the old server, by number, such as Unraid's `nobody` and `users` (99 and 100), and root where it had them, so an app that runs as a user of its own can still write its data. A file or folder whose owner or group is one this server keeps for itself comes over owned by its migration user instead: a user or group below 100 that this server has, any from 100 to 999, which this server gives the users and groups of the software it installs, whether or not one has it yet, but the `users` group, a system user or group or one with a name the system keeps from 1000 on, the IDs of this server's accounts, and those from 60000 on, such as 65534, `nobody` here. The **Copies** tab says how many of an app's files kept their owners and names those it couldn't keep: give those files to the user their app runs as. A share's files don't keep their owners: they come over in root's name and the group `users`, open to everything on this server as they were on the old one, so the apps and the share's users reach them alike. Disks kept as pools of this server's keep their files as they are, and the files people add to a share there later are open to the apps too.
- **Network settings.** The old server's address, bridge and bonding stay behind: set this server's in Network.
- **Disk shares.** Each disk Unraid shared on its own stays behind; the user shares come over.
- **The system share.** It holds Unraid's `docker.img` and `libvirt.img`, which nothing here uses.

Paths that are neither in a share nor on a pool or array disk, such as an Unassigned Devices disk below `/mnt/disks`, stay behind too, with the container or VM that uses them in the plan.
