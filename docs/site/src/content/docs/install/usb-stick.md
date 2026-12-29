---
title: "Run from a USB stick"
description: "Start Racksail from a USB stick, run it from memory and keep every drive bay for data, as Unraid does."
---

Racksail can run from a USB stick instead of a system disk, as Unraid does. The server starts from the stick, copies the system into memory and runs there. Everything it has to keep is on a pool of its own disks, so every drive bay is free for data. The stick is only written when a setting it holds changes or a new version arrives, and the server goes on without it once it has started.

A server with a disk to spare for the system is better off with [Racksail installed on it](../iso/):

| | Installed to a disk | From a USB stick |
|---|---|---|
| The system is | On a disk of its own, or on two as a mirror | On the stick, and in memory while the server runs |
| Memory | 1 GB or more | 2 GB or more: the system takes about half a gigabyte of it |
| Debian's updates | Install while the server runs | Come as a new image, which takes a restart |
| Databases, PHP, mail and other software a NAS doesn't need | On the system disk | Installed into memory at each start, from a copy on the pool |
| Packages and files under `/etc` you change by hand | Stay | Are gone after a restart |
| Processors | amd64 and arm64 | amd64 |

Everything else is the same, the panel and its modules included.

## What you need

- **A USB stick of 8 GB or more.** USB 2 is fast enough: the server reads about 0.6 GB from it when it starts, and hardly anything after that.
- **2 GB of memory**, better 4 GB, and 8 GB for virtual machines or ZFS.
- **A machine that starts from USB**, with UEFI or BIOS and an amd64 processor. Secure Boot can stay on.
- **A disk for the server's own data**: its settings, users and logs, and what its services remember. It goes in a folder of its own on a pool, beside your files if you like. An SSD suits it best, since the server writes to it all the time, which also keeps hard disks from sleeping.

## Write the stick

Get `racksail-<version>-amd64-usb.img.xz` from the [Download page](../download/), and [check it](../download/#check-a-download). Image writers take the file as it is: balenaEtcher and Raspberry Pi Imager on any computer, and Rufus on Windows. On Linux, with the stick at `/dev/sdX`, this writes it too:

```sh
xz --decompress --stdout racksail-1.2.3-amd64-usb.img.xz | sudo dd of=/dev/sdX bs=4M conv=fsync status=progress
```

Everything on the stick is erased.

If the server then doesn't find a network card or a disk, write `racksail-<version>-amd64-usb-firmware.img.xz` instead. It adds Debian's non-free firmware for processors, network cards, storage controllers and graphics, and takes about 0.15 GB more memory. Firmware for Wi-Fi isn't in it, since Racksail connects servers by cable.

## Test the memory

Everything a server writes to its disks goes through its memory first, so memory that fails damages files without anyone noticing. If you never tested the machine's, do it before the first start. The stick shows a menu for three seconds: press an arrow key to stop it there, pick **Memory test**, and let it run overnight. It goes over the memory again and again until you press <kbd>Esc</kbd>, which restarts the machine.

A single error is one too many. Test the modules one at a time to find the bad one. If they are fine alone, look in the machine's firmware settings for a profile such as XMP, which runs memory faster than standard, and turn it off.

With Secure Boot on the menu has no memory test, since only signed software starts then. Turn it off for as long as the test runs.

Memory can also start failing later. Monitoring warns when the kernel reports [errors that often mean failing memory](../../modules/monitoring/#kernel-errors): test it again then.

## The first start

1. Start the machine from the stick. Most show a menu of what to start from when you press a key as they come on, often <kbd>F11</kbd> or <kbd>F12</kbd>.
2. The server's screen shows the panel's address and a setup code. Open the address in a browser, and make the panel's first admin with the code.
3. The [setup wizard](../../getting-started/setup-wizard/) begins with a step of its own, **Data**. Turn on the Storage module there, then make a pool of empty disks, or take in one that your disks already have, and choose it for the server's own data. Until you do, no disk is written to.
4. Give the server a login for SSH and its own screen there as well, or leave that for later. It's for when the panel can't be reached, and isn't one of the panel's users.
5. The server moves what it has so far to the pool and restarts, which takes a minute or two. The page goes on by itself when the server is back.

A server that has no pool for its data yet keeps nothing: a restart clears its settings, users and logs. The panel says so on every screen until you choose one.

**Settings → USB stick** shows all of this later on: which pool has the data, the stick's state and the login. The data can also move to another pool from there.

Coming from Unraid, you can keep its disks where they are, its cache pool included: see [On the old server, from a USB stick](../../migration/unraid/#on-the-old-server-from-a-usb-stick).

## What is where

| Place | What it holds |
|---|---|
| The stick | The system's image and the one before it. The server's name, network, time zone, keyboard and language, its firewall's rules, its SSH settings and keys, the panel's certificate and `racksail.toml`, the administrator's login, and which pool has the data. An encrypted copy of the panel's settings |
| The pool, in the folder `.racksail` | Everything else the server keeps: `/var/lib`, `/var/log`, `/srv`, `/home`, `/root`, `/opt` and a few more, and the copies of installed packages |
| Memory | The running system, and what is written anywhere else |

Apps, shares and backups use the pool like any other, without the server's own folder: `.racksail` is empty in `/mnt/racksail/<pool>`, even for an app that has the whole pool. Back the server's own data up with the [backups module](../../modules/backups/), which knows where each part of it is.

The stick is an ordinary FAT32 disk named `RACKSAILUSB`, which any computer can read. That makes it easy to back up, and it means that whoever has the stick can read the server's keys and the hash of the administrator's password. Keep it as safe as the server itself. The panel's passwords and keys aren't on it, except in the encrypted copy.

Racksail writes every service's configuration again at each start. So a file you change by hand under `/etc`, or a package you install with apt yourself, is gone after a restart, unless it's one of those the stick keeps. Set things up in the panel, where they last.

## Updates

**Racksail** updates itself in place, as [on every server](../updates/), without a restart. Once the new release has proved itself, the stick gets it too. **Roll back** takes it off the stick again.

**Debian's updates** come as a new image, since what is installed into memory would be gone after a restart. Images come out with every release of Racksail, and within a day when Debian fixes a security hole in something they have. **Settings → Updates** shows them under **System image**:

1. The server looks for a new image every day, and an hour after a look that failed. **Put it on the stick** downloads what the stick lacks of it, checks its signature and writes it beside the one the server runs. **Only Debian's updates** does the same but keeps the Racksail you have.
2. The next restart tries the new image. If it doesn't work, or doesn't start at all, the server goes back to the image before by itself, after 15 minutes at most. Should it stand still before that, switch it off and on again, which has the same effect. That's also why the panel doesn't restart the server or shut it down until the image has shown that it works.
3. **Go back to** the image before is there afterwards as well. If that one has an older Racksail, the panel has its settings from before the update again, and the newer Racksail waits until you install it.

With **Install Debian's security updates as they come out** on, the server does the first step by itself, and it restarts into the new image when **Reboot by itself when an update needs it** is on, at the time set there. It takes a new Racksail that way only with **Install new releases by themselves** on, and not one you went back from.

The stick's own menu, on the server's screen for three seconds at each start, lists both images. One picked there runs until the next restart, and **Keep this image** in the panel makes it stay.

## A spare stick

USB sticks wear out. With a second one plugged in, **Settings → USB stick → Make a spare stick** writes it with the same image and settings, which takes a few minutes. Pull it out and put it away. When the server's own stick breaks, plug the spare in instead and start the server: whatever changed since is on the pool.

Make the spare again after Racksail was updated, and after the server's data moved to another pool. An older Racksail can't use what a newer one has written, so a server that starts from such a spare waits, and says why.

## When something is missing

### The stick breaks

The server goes on running, and the panel says that the stick is away. Without a spare, write a new stick and start from it. In the wizard's **Data** step:

1. Choose **One whose stick broke**.
2. Turn on Storage, and take in the pool that has the server's data. Its disks keep what they hold. If it's a ZFS pool, allow [ZFS](#zfs) first.
3. Choose the pool and bring the server back. It restarts with its name, address, users, shares and apps.

The new stick needs the server's version of Racksail or a newer one. If the server has other pools on ZFS, it compiles that again, so the shares and apps come back a few minutes after the panel does.

### The pool with the data isn't there

The server starts without it and waits. The panel's address then shows a page that says which disks are missing, and so does the server's screen. Nothing new is set up in the pool's place, and the administrator's login for SSH still works. Connect the disks, and the server restarts by itself. It needs its stick for that, and the page says so while the stick isn't plugged in. A pool that keeps everything on more than one disk starts without one of them.

If the pool isn't coming back, **Start without this pool** on that page makes the server a new one that keeps its name, network and login. It asks for the code on the server's screen.

### The pool with the data is lost

Once a day, after something changed, the stick gets a copy of the panel's settings, encrypted with the server's [backup key](../../modules/backups/). It needs the Backups module and its key. **Download a copy** under **Settings → USB stick** gives you one to keep somewhere else, which also helps when the stick is lost along with the pool.

On a new server, choose **One whose data is lost** in the wizard's **Data** step, and give it the copy and the backup key. The panel restarts with the users, shares and apps of the old server, and sets them up once you've chosen a pool for its data. The files in the shares and the apps' data come back from [backups](../../modules/backups/), not from this copy.

### A new start

To have a stick start as a new server, start from it without the pool and choose **Start without this pool**, or delete the folder `settings` on the stick with another computer. The second way also deletes the copy of the panel's settings.

## ZFS

Debian has ZFS only as source code, so each server compiles it. Allow ZFS in the [Storage](../../modules/storage/) module, and the first ZFS pool starts that, which takes four to seven minutes on two processors. What it makes stays on the stick. An image with newer Debian packages gets its own before the server offers to restart into it, and Racksail's own updates keep the one they have.

With Secure Boot on, the machine also has to accept the key the server signs it with. The panel shows how: you confirm the key once, at the server's screen, when it restarts. After that the pool is made by itself. If the server has no pool for its data yet, that restart clears its settings, and it comes back as a new server. ZFS and the key are on the stick by then: sign in with the new setup code, allow ZFS, and make the pool again or take it in.

Without a pool for the server's data, ZFS is compiled in memory, which takes a server with 4 GB. One with less needs a pool of another kind first.

The server's own data can be on the ZFS pool. ZFS uses at most half of the memory for its cache.

## Limits

- The pool with the server's data can't be encrypted, since the server needs it before anything can open it. It also can't join several disks that each have files of their own, as SnapRAID pools do. Your other pools can be either.
- Images are for amd64 only.
- Joining a [cluster](../../modules/cluster/) from a stick isn't supported yet.
- Moving from a stick to a system disk, or the other way round, isn't automatic. Set the server up the new way, then [restore a backup of the whole server](../../modules/backups/#restore-the-whole-server) on it.
