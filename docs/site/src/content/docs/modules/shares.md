---
title: "Shares"
description: "SMB, NFS and WebDAV shares, share users, permissions, Time Machine and the recycle bin."
---

The shares module shares folders with the computers, phones and TVs on your network. A share is reached over SMB, which Windows, macOS, Linux, Android and iOS all speak, over NFS for Linux and other Unix machines, and over WebDAV through the edge, with HTTPS, from anywhere you allow. Each share keeps its data in a volume of a storage pool, so it can have a quota and snapshots of its own.

The module needs the storage module. Samba is installed the first time a share is reached over SMB, and the kernel's NFS server the first time one is reached over NFS; each goes again when the last share that used it does.

## Adding a share

**Shares → Add a share** asks for:

- **A name**, which is what computers on the network see, such as `Media` or `Backups`. Use letters, digits, dots, dashes and underscores.
- **The pool** its data goes in, and a **quota**, the most it may hold. Leave the quota empty for no limit.
- **How it is reached**: SMB, NFS, WebDAV, or several of them.
- **Who may use it**: share users and share groups, each allowed to read, or to read and change files.

The preview lists what the change does before anything happens: the volume made for the share, the software installed the first time, and the settings Samba and the NFS server get.

Once the share is there, its page shows how to reach it, such as `\\nas\Media` from Windows, `smb://nas/Media` from a Mac, or the address NFS clients mount.

## Share users and groups

Share users are the people who sign in to shares, each with a name and password of their own. They aren't people who sign in to the panel, and they can't sign in to the server any other way. **Shares → Users** adds them, changes their passwords and turns them off without removing them.

Share groups give access to people together, such as `family` or `accounts`. Give a group access to a share, and every member of the group has it; add someone to the group later and they get it too.

Files people make over SMB and WebDAV belong to them, so the owner of a file is the person who made it. Over NFS, files belong to the user ID of whoever made them on their own machine.

## Permissions, guests and read-only shares

Each person or group with access to a share may **read**, or **read and write**. Nobody else gets in.

- **Guest access** lets people in without a share user: to read, or to read and write. It suits a folder of installers or a drop box for scans. Guests only reach shares over SMB and WebDAV.
- **Read-only** shares can't be changed over the network by anyone, whatever their access. Change them through the file manager, or turn read-only off for a while.
- **Hidden** shares are left out of the list computers browse, but can still be opened by typing their name.

## Time Machine

Turn on **Time Machine** for a share and Macs on the network offer it as a backup disk. Give each Mac's owner write access, and set the most the backups may take: Time Machine thins out its oldest backups as it gets there. Without a limit of its own it uses the share's quota.

A Time Machine share needs SMB and a share user's sign-in, so it can't be read-only or open to guests.

## Recycle bin

With the **recycle bin** on, files deleted over SMB are moved to a hidden `.recycle` folder in the share, one folder per person, instead of being deleted. Choose how many days they are kept, or keep them until someone empties the bin. **Empty the recycle bin** on the share's page removes them for good, all of them or only those deleted a while ago.

Files deleted over NFS or WebDAV, and through the file manager, are deleted at once.

## Snapshots and previous versions

Turn on **snapshots** and the share is snapshotted every hour, day or week, keeping as many as you choose, 14 unless you say otherwise. Snapshots are read-only copies of the whole share as it was, and they take space only for what changed since.

On Windows, right-click a file or folder in the share and choose **Restore previous versions** to open, copy or restore it as it was in any snapshot. **Take a snapshot** on the share's page takes one now, such as before reorganizing a folder.

Snapshots need a pool that can take them, such as a Btrfs pool.

## NFS

NFS has no passwords: it trusts the machines you name. List the addresses or networks that may mount the share, such as `192.168.1.0/24`, and for each one whether it may write. By default, root on those machines is treated as nobody on the server; choose to treat everyone as nobody, for a media player that only reads, or no one, for a machine you trust completely.

## WebDAV

WebDAV shares are served by the edge with HTTPS, and people sign in with their share user. Guest shares can be read without signing in. WebDAV works from file managers on every system and from phone apps, and through the internet if you open the edge to it.

## Backups

Shares, share users and share groups are part of the server's backups, and so is the data of each share. Snapshots and the recycle bin are not backups: they live on the same disks as the share.
