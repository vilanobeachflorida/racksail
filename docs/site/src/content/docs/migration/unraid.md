---
title: "From Unraid"
description: "Bring shares, containers and virtual machines over from an Unraid server."
---

Racksail brings an Unraid server's shares, Docker containers and virtual machines over in one of two ways. Moved into this server, its disks keep their files: the array's data disks become a pool of this server's, its cache pools come with them, and everything else comes over on top of them. Nothing on the old disks is written while the migration reads them, and the old parity disk is never touched, so the old server can be put back together until the new parity checks out. Or the old server keeps its disks and runs on, and the files are copied over the network. See [Moving to Racksail](../overview/) for the steps every migration goes through.

Turn on [Storage](../../modules/storage/) for the disks, [Shares](../../modules/shares/) for the shares and their users, [Containers](../../modules/containers/) for the Docker containers and [Virtual machines](../../modules/vms/) for the VMs before you scan. The plan says which of them are still off.

## Read the server

Choose **Unraid** when you start the migration, then how Racksail reads the server:

- **Over SSH, while it runs, its disks staying in it.** Give its address and sign in as `root`, with root's password or a key in root's `authorized_keys`. Racksail reads the flash drive under `/boot/config`, the disk assignments Unraid keeps in `/var/local/emhttp/disks.ini`, the VM definitions in `/etc/libvirt/qemu` and the sizes of the VMs' disk images, with programs that only read. Copying the data then reads the files over the network with rsync, from where Unraid serves them: each share from `/mnt/user`, with whatever of it is still on a cache pool, and the containers' and VMs' files from the paths they use. The old server keeps running until you switch; stop its containers and VMs before the last copy, so their files don't change while they are read. **The old disks**, **Disks for the new parity** and **Encryption key** don't apply.
- **From its flash drive, its disks moved into this server.** Plug the flash drive into this server and mount it read-only below `/mnt` or `/media`, or copy what is on it into a directory there, and give that directory. The flash drive holds the shares, users, network settings, Docker templates and plugins, but Unraid keeps the disk assignments in a file of its own format, so copy what the migration needs onto the flash drive first, on the old server while it still runs:

```sh
mkdir -p /boot/racksail/qemu
cp /var/local/emhttp/disks.ini /boot/racksail/disks.ini
cp /etc/libvirt/qemu/*.xml /boot/racksail/qemu/
du -ab /mnt/user/domains > /boot/racksail/vdisks.txt
```

`disks.ini` says which disk is in which slot; without it the scan stops and says so. The VM definitions are only in `/etc/libvirt/qemu` while the VM service runs. `vdisks.txt` gives the sizes of the VMs' disk images: add a `du -ab` line for every other directory a VM keeps a disk in, such as a pool's own `domains` directory. A VM whose disk images have no size there is left out, and the plan says which.

## The old disks

When the migration reads the flash drive, **The old disks** says what becomes of the disks moved in:

- **keep**, the default: the array and each cache pool become pools of this server's, taken in by the storage module as [Take in disks](../../modules/storage/) does. Each disk is found by its serial number and mounted read-only with the filesystem it has, XFS, Btrfs or ZFS, and the array's data disks are pooled into one place, as `/mnt/user` was. The shares', containers' and VMs' files stay where they are and are used there, without being copied. The pools stay read-only until the migration finishes.
- **copy**: the disks are mounted read-only for the migration alone, everything is copied onto this server's own pools, and the disks are let go when the migration finishes, as they were.

Disks Unraid encrypted are opened with **Encryption key**: the passphrase the old server asked for when the array started, or the key file it was given. The key is kept as the migration's secret, then as the pool's.

### Parity

The old parity disks never join the pool: Racksail builds new parity with SnapRAID on the disks you name in **Disks for the new parity**, by their serial numbers separated by commas, up to six. Each has to be empty and at least as large as the largest data disk, and none may be one of the old server's disks: the scan refuses a serial number of the old array or a cache pool. With no disk named, the array comes over without parity, and you can add a parity disk to the pool later.

Parity is built when you make the pool writable on its page in **Storage**, once the migration has finished, and it takes hours. Leave the old parity disk as it is, unplugged or unused, until the new parity has been built and a check of it passes: until then it still protects the old array, which you can put back into the Unraid server as it was. Once the check passes, the old parity disk is yours to wipe or add to a pool.

The scan refuses an array whose data disk is disabled, missing or emulated: its files are only in the old parity, which doesn't come over. Rebuild or replace the disk on the Unraid server first, then scan again.

## Before you move the disks

- **Run the mover.** A share that uses a cache pool keeps its new files there until the mover moves them to the array. The plan lists the shares that do: run the mover on the old server and wait for it to finish, or what is still on the cache stays behind when you keep only the array.
- **Stop the array**, then shut the server down, and move the disks, those of the cache pools too, into this server. Their slots don't matter: each disk is found by its serial number.

## What comes over

| On Unraid | Here |
|---|---|
| The array's data disks | A parity pool of the same disks, with their files, and SnapRAID parity on the disks you chose |
| Cache pools | Pools of the same disks and filesystem, Btrfs, ZFS or XFS |
| Shares | Shares on the pool they lived on, exported over SMB as they were, over NFS when Unraid exported them so, and for Time Machine when Unraid did; a public share lets guests in, and a secure one lets them read |
| Users | Share users, with read or write access to each share as its secure or private settings gave them |
| Docker containers | Apps from the templates in `/boot/config/plugins/dockerMan/templates-user`: the image, ports, paths and variables, with the appdata folders as the apps' data and masked variables as secret ones |
| Virtual machines | Machines from their libvirt definitions, read by the [Virtual machines](../../modules/vms/) module's import: CPUs, memory, firmware with Secure Boot and the TPM, network cards and disk images |

With the disks moved in and kept, each share's folder becomes the share's volume where it is on the pool, and stays read-only while the pool does: turn **Read-only** off in each share's settings once you made the pool writable. Copied, from the disks or over the network, the shares' files go on this server's own pools instead, and the array and cache pools don't come over as pools. An app's path that is a whole share becomes that share, and one below `appdata` the app's data; a path in part of another share is listed for you to map on the app's page. A VM's disk images come with it when they are in a share or on a pool or array disk.

## What stays behind

The plan lists each of these, with what to do instead:

- **Passwords.** Unraid keeps users' passwords only as Samba's hashes, so share users come over turned off: set a password for each on its page in Shares.
- **Plugins.** They change Unraid itself, so none comes over. Look in the catalog for an app that does what a plugin did.
- **PCIe ACS override and vfio-pci bindings.** This server doesn't override ACS, so a VM gets only devices that are in an IOMMU group of their own here. Pass devices through from the VM's page.
- **Devices.** Devices, GPUs and USB devices passed to containers and VMs belong to the old server: give them this server's on their pages. So are a container's extra `docker run` parameters and privileges, and the images in a VM's CD drives.
- **Network settings.** The old server's address, bridge and bonding stay behind, and so do the addresses of their own containers had on its LAN: set them in Network and on each app's page.
- **The system share.** It holds Unraid's `docker.img` and `libvirt.img`, which nothing here uses.

Paths that are neither in a share nor on a pool or array disk, such as an Unassigned Devices disk below `/mnt/disks`, stay behind too, with the container or VM that uses them in the plan.
