---
title: "Shares"
description: "SMB, NFS and WebDAV shares, share users, permissions, Time Machine and the recycle bin."
---

The shares module shares folders with the computers, phones and TVs on your network. A share is reached over SMB, which Windows, macOS, Linux, Android and iOS all speak, over NFS for Linux and other Unix machines, and over WebDAV through the edge, with HTTPS, from anywhere you let in. Each share keeps its data in a volume of its own in a storage pool, so it has its own quota and snapshots.

The module needs the storage module, and a pool to keep shares in. Its software is installed the first time a share needs it: Samba, with Avahi and wsdd, which announce the server to Macs and to Windows, for the first share reached over SMB; the kernel's NFS server for the first reached over NFS; and Apache, which serves WebDAV, for the first reached over WebDAV. Each stops while no share uses it, except an Avahi that was installed before, announces services of its own, or another module uses: that one keeps running. All of it comes from Debian but wsdd, which Debian 13 has no package of: that is one small file from its own project's release, checked against the checksum pinned in Racksail, which Debian's Python runs.

## Adding a share

**Shares → Add a share** asks for:

- **The name** computers on the network see, such as `Media` or `Backups`: up to 64 letters, digits, dots, dashes and underscores. Names SMB keeps for itself, such as `homes` and `printers`, can't be used.
- **The pool** its data goes in, which can't change later, and a **quota**, the most the share may hold, in GB. Leave the quota empty for no limit. A pool that can't keep quotas, or is read-only, says so.
- **How it is reached**: SMB, NFS, WebDAV, or several of them.
- **Who may use it**: share users and share groups, each allowed to read, or to read and change files, and whether guests come in.
- **What it keeps**: Time Machine backups, a recycle bin and snapshots, each described below.

An administrator chooses whether the share is the server's own or belongs to an account; an account's people make shares for their account. The preview lists what the change does before anything happens: the volume made for the share, the software installed the first time, the firewall opened for it and the settings Samba, the NFS server and the WebDAV server get. Deleting a share deletes its volume and the data in it, unless the share is made of a folder that was on the pool already, as below: that folder stays.

### A folder already on a pool

A pool's page on the storage screen lists the folders at the top of the pool, such as those of disks [taken in](../storage/#checking-the-files-and-sharing-folders-where-they-are) from an old server, and **Share** beside one opens this form for a share of that folder where it is, on its pool and named after it; change the name if you like. Nothing is copied or moved. The folder and its files keep their owners and permissions, then and once the pool is writable, so, as with the shares of an Unraid server described below, the share's files are open to everything that runs on the server, and apps such as Plex reach them through the share. Such a share has no quota and takes no snapshots, and only the server's own shares are made this way.

In a pool that is still read-only the share is read-only too, and stays so until the pool is writable: make it writable on its page, then turn **Read-only** off in the share's settings. A folder is shared once: a folder that is shared already links to its share instead, and a folder inside or around another share's folder, or one Racksail keeps its own data in, can't be. Deleting the share leaves the folder and its files where they are.

Through the API, the command line and the assistant, such a share names its folder as `existing`, with its `pool` and `openFiles`, and `GET /api/v1/storage/pools/{id}/folders` lists the folders a pool has.

## Connecting

The share's page shows how to reach it, each address ready to copy:

- **Windows**: `\\nas\Media`, typed into File Explorer's address bar or used to map a network drive.
- **Mac and Linux**: `smb://nas/Media`, in Finder's **Go → Connect to Server**, or a Linux file manager.
- **NFS**: the `mount -t nfs4` command for the share's path.
- **WebDAV**: the share's `https://` address, on the WebDAV host name or, without one, at a port of the server.

`nas` stands for the server's host name.

While a share is reached over SMB, the computers on your network find the server without anyone typing its address:

- **Macs** list it in Finder's sidebar under **Network**, drawn as a rack server, and list its Time Machine shares in Time Machine's settings, through Bonjour, which Avahi answers for.
- **Windows** lists it under **Network** in File Explorer, in the workgroup in the module's settings, through WS-Discovery, which wsdd answers for.

Both are on unless you turn them off under **Settings → Shares**, as you might on a network you don't trust, such as a data center's. Then open a share by its address; once connected, computers remember it. Hidden Time Machine shares aren't listed in Time Machine's settings either: they open by name only.

Shares don't depend on being found this way. When Racksail can't set up what announces the server, such as while the server has no way out to the internet to install it, its shares open by their address all the same. Their pages say which computers may not list the server and why, and Racksail tries again every 15 minutes.

## Share users and groups

Share users are the people who sign in to shares, each with a name and password of their own. They aren't people who sign in to the panel, and they can't sign in to the server any other way. **Shares → Share users** adds them, sets new passwords, changes their groups, and turns them off without removing them. Names are up to 17 lowercase letters, digits, dots, dashes and underscores, starting with a letter. Passwords are at least 8 characters and at most 72 bytes, on one line: the WebDAV server reads no more than 72 bytes of a password, which is 72 letters without accents and fewer with them. A password outside those is refused in the preview, whether it comes from the screens, the API, the command line or the assistant, before anything is made. Samba and the WebDAV server take a new password once the change is applied.

Guessing a share user's password is slowed down by lockouts, as signing in to the panel is. A share user who gives 10 wrong passwords within 15 minutes is locked out for 15 minutes, wherever the guesses come from; both numbers are in the module's settings. Samba counts the wrong passwords given over SMB and locks the user out of SMB, and Racksail counts those the WebDAV server logs and locks the user out of WebDAV, each by itself. Lockouts go by share user, since every WebDAV client reaches the WebDAV server through the edge, and programs on the server reach Samba from the server itself. Trying one password on many share users is slowed down by address instead: the network module's SMB and WebDAV watchers ban an address that keeps failing to sign in, from the sign-ins Samba refuses and those the edge sees the WebDAV server refuse, as its **Bans** say. Samba logs the sign-ins it refuses for them, and where any share lets guests in, the sessions it sets up as well, which tell a guest coming in from a wrong name.

A share user who signs in with the right password where a share doesn't let them, such as a reader writing, is told they may not, rather than asked for the password again, over SMB and WebDAV both. Over WebDAV that tells whoever signed in that the password was right, but only after each wrong one counted towards the lockout and the address's ban, so guessing gets no more tries. Samba refuses a share user who is turned off only once their password is right, so that refusal doesn't count towards a ban; the WebDAV server doesn't know a turned-off share user at all and refuses their every request as a wrong password, which counts, as the network module's **Bans** say.

**Shares → Share users** says until when someone is locked out of WebDAV, with **Let them sign in again** beside them to end the lockout at once. Samba doesn't say whom it locked out, so **Let them sign in again** is also in each share user's menu, and ends both lockouts.

Share groups give access to people together, such as `family` or `accounts`. Give a group access to a share and every member has it; add someone to the group later and they get it too.

A share user belongs to the server or to an account, like the shares they reach, and a share only lets in share users and groups of its own owner.

Files people make over SMB belong to them and to the shares' group, so everyone with write access to the share can change them. Files made over WebDAV belong to the WebDAV server. Over NFS, who owns a file depends on how the client is treated, below.

Nobody else on the server may open a share's files, so an app gets to them only in the shares' group, which the catalog's apps run in. The shares of an [Unraid server](../../migration/unraid/) are the exception: its apps run as users of their own, `nobody` and `users` (99 and 100), and go on doing so here. Such a share's files are open to everything that runs on this server, as they were there, and its page says so. Files taken in place keep their owners and permissions, and new ones belong to the group `users`, for everyone on the server to read and change. Who reaches the share over the network is up to its access like any other's.

## Permissions, guests and read-only shares

Each share user or group with access to a share may **read**, or **read and change** files. Nobody else gets in.

- **Guests** come in without a share user, over SMB and WebDAV: they may read, or read and change files over SMB. It suits a folder of installers or a drop box for scans. Over WebDAV guests only ever read, since the edge can make the share reachable from anywhere. When guests may only read, the share users and groups who may read and change files still change them once they sign in, so a family's photos can be open to everyone to look at while only some add to them.
- **Read-only** shares can't be changed over the network by anyone, whatever their access.
- **Hidden** shares are left out of the list of shares a computer shows when it opens the server, but still open by their name.

## Suspended accounts

When the hosting module suspends or terminates an account, nobody reaches the account's shares and its share users can't sign in, over SMB or WebDAV, until the account is unsuspended or reinstated. Connections open to the shares are closed, and Macs no longer list its Time Machine shares. The shares list marks the account's shares **Suspended**, and each share's page says why nobody reaches it. Their data, settings and share users are kept as they are.

## Time Machine

Turn on **Time Machine** for a share and Macs on the network can back up to it. Give each Mac's owner access to read and change files, and set the most the backups may take: Time Machine thins out its oldest backups as it gets there. Without a limit of its own it uses the share's quota, and its limit can't be more than the quota.

On the Mac, choose the share in Time Machine's settings, which lists it while the server is announced to Macs; otherwise connect to it once in Finder first. A Time Machine share needs SMB and a share user's sign-in, so it can't be read-only or open to guests.

## Recycle bin

With the **recycle bin** on, files deleted over SMB are moved to a hidden `.recycle` folder in the share, one folder per person, instead of being deleted. Choose how many days they are kept; Racksail removes what has been kept longer every few hours. With 0 days they stay until someone empties the bin. The share's page says how many files the bin holds and how much space they take, and **Empty the recycle bin** in its menu removes them for good, all of them or only those deleted a while ago.

Files deleted over NFS or WebDAV are deleted at once, and WebDAV doesn't show the recycle bin.

## Snapshots and previous versions

Turn on **snapshots** and the share is snapshotted every hour, day or week, keeping as many as you choose, 14 unless you say otherwise; older ones are removed as new ones are taken. Snapshots are read-only copies of the whole share as it was, and they take space only for what changed since.

On Windows, right-click a file or folder in the share and choose **Restore previous versions** to open, copy or restore it as it was in any snapshot. **Take a snapshot** on the share's page takes one now, such as before reorganizing a folder, and the page lists the snapshots there are. When a scheduled snapshot can't be taken, the share's page says why, and it's tried again an hour later.

Turning snapshots off stops taking them, but keeps those already taken, which still take space and still show among previous versions. The share's page lists them with **Remove** beside each, and **Remove all** once there are several; you type the snapshot's name, or the share's, before they go. Removed snapshots free their space and can't be brought back.

Snapshots need a pool that takes them: a Btrfs or ZFS pool, or an mdadm array formatted with Btrfs. On Btrfs a share's snapshots are kept beside it, out of its quota; on ZFS the share is a dataset of its own, whose snapshots the storage module takes, and they also show among the volume's snapshots on the storage screen. A share a migration took in place, or one made of a folder already on a pool, keeps its files in a folder rather than a volume of its own, so it takes none, and a share on a pool that is read-only takes none until the pool is made writable.

## NFS

NFS has no passwords: it trusts the machines you name. List the addresses or networks that may mount the share, such as `192.168.1.0/24`, and for each one whether it may only read, and who its users act as:

- **Everyone acts as the shares' guest**, the default: whatever user writes on the client, the server treats it as nobody in the shares' group. It suits a media player or a machine many people use, and works with any client as it is.
- **Only root acts as the guest**: root on the client acts as the guest, and other users keep their user and group IDs.
- **Users keep who they are**, root too, for a machine you trust completely.

A share's files belong to the shares' group, and nobody outside it may open them. So where users keep who they are, a user on the client other than root opens the share only as a member of a group with the same ID as the shares' group on the server. The share's page gives that ID under **How to connect**: make a group with it on the client, such as with `groupadd -g 996 racksail-shares`, and add the people who use the share to it. Files they make belong to them and to their own main group, with the permissions their umask leaves, so others with access change those files only when that main group is the shares' group and the umask leaves the group write access, as `umask 002` does. Where a client's users can't line up with the shares' group, let everyone on it act as the shares' guest. On a share that came from an Unraid server the guest is Unraid's `nobody`, in the group `users`, with the ID 100.

The server speaks NFS version 4 only, on port 2049. Only the server's own shares are reached over NFS, since NFS can't tell an account's people from anyone else on a trusted machine. The shares of a Btrfs, mdadm or parity pool are folders of one filesystem, so the NFS server checks that every file a machine asks for is in the share it mounted, and no machine reaches another share of the pool; a share on ZFS is a filesystem of its own, which needs no such check.

## WebDAV

WebDAV shares are served through the edge with HTTPS, at the WebDAV host name, and people sign in with their share user. Without a host name in the module's settings, they get a name under the server's own or, while the panel has no full host name, [a port of the server](../containers/#without-a-host-name). The panel's certificate is the one served at that port, so a WebDAV app that won't accept a certificate your devices don't trust needs a host name there. WebDAV works from file managers on every system and from phone apps, and from anywhere the edge is reached. The WebDAV server sleeps until a client connects. A share user who tries what the share doesn't allow them, such as changing files in a share they may only read, is told they aren't allowed rather than asked for their password again.

## The firewall

The firewall lets in what shares need while a share uses it, only from the networks in the module's settings: the private and link-local networks unless you name others.

| Port | For |
|---|---|
| 445/tcp | SMB, while a share is reached over it |
| 2049/tcp | NFS, while a share is reached over it |
| 5353/udp | Bonjour, while a share is reached over SMB and the server is announced to Macs |
| 3702/udp and 5357/tcp | WS-Discovery, while a share is reached over SMB and the server is announced to Windows |

The change that first needs a port says so in its preview. WebDAV comes through the edge, on its HTTPS port or at the port it has in place of a host name. None of these is opened to everyone, which is why turning the module on names no ports of its own.

## Quotas and space

A share's quota is its volume's, so the share can't hold more whichever way files arrive. Shares are measured every ten minutes: the shares list and the share's page show what each takes against its quota, and a share that takes 90% of its quota is flagged on the home screen's card, with an event, `shares.share.quota_reached`, and another, `shares.share.quota_cleared`, once it has room again. A pool's page on the storage screen lists the shares kept in it on its **Shares** tab.

## Backups and archives

Shares, share users and share groups are part of the server's backups, and so is the data of each share, without its recycle bin. Snapshots and the recycle bin are not backups: they live on the same disks as the share.

An account's portable archive carries its share users, with their passwords, its share groups with their members, and its shares with their data and the users and groups who may reach them, so importing it, or migrating the account from another server, brings them back. A share user that comes without a password, or with one Samba and the WebDAV server can't take, is turned off with a new one until someone sets theirs.

A migration from a home server, such as an Unraid server whose disks move into this one, can take its shares in place: each share's folder stays where it is on those disks and becomes the share's volume, without copying. While the pool they make stays read-only, so do the shares, and their files are read as they are; once you make the pool writable, turn **Read-only** off in each share's settings.

## Settings

Under **Settings → Shares**:

| Setting | What it does |
|---|---|
| Workgroup | The workgroup Windows computers see the server in, `WORKGROUP` unless changed |
| Server description | How computers on the network describe the server, `Racksail` unless changed |
| Networks that may reach SMB and NFS | The addresses and networks the firewall lets reach SMB and NFS shares; the private and link-local networks when left empty |
| WebDAV host name | The host name WebDAV shares are served at; when left empty, a name under the server's own, or a port of the server while the panel has no full host name |
| Announce to Macs | Whether Avahi announces the server and its Time Machine shares over Bonjour; on unless turned off |
| Announce to Windows | Whether wsdd announces the server with WS-Discovery; on unless turned off |
| Wrong passwords before a lockout | How many wrong passwords a share user may give within the lockout's minutes before they are locked out of SMB and WebDAV, from 3 to 100; 10 unless changed |
| Lockout minutes | How long a lockout lasts, and how long a wrong password counts towards one, from 1 to 1440 minutes; 15 unless changed |

## Health, metrics and events

The module's health checks say whether Samba, the NFS server and the WebDAV server's socket are up while shares use them, whether Avahi and wsdd are while they announce the server, which shares failed, and whether the WebDAV server's log has been unreadable for over a minute, which leaves wrong passwords given over WebDAV locking nobody out. Its metrics give what each share takes, its quota, its snapshots and what its recycle bin holds, the number of share users and of those locked out of WebDAV, and whether each service is up. It sends events when a snapshot is taken or fails, when a recycle bin is cleaned, when a share reaches its quota and when a share user is locked out of WebDAV.

## For add-ons

Add-ons patch Samba's settings through two hook points: `system.samba.global` for the global settings, and `system.samba.share` for one share's. They may only keep Samba as strict as Racksail makes it, or make it stricter, and tune it: the protocol floor, encryption, signing, logging, the networks let in or kept out, the files a share hides or refuses, and how files are cached and synced. A patch that sets anything else is refused with the change it came with.

## Turning the module off

Turning the module off stops Samba, the NFS server, the WebDAV server and wsdd, and keeps everything. The server is no longer announced to Macs, and Avahi stops too unless it was installed before, announces services of its own, or another module uses it; turning it on again starts those its shares use. Removing it uninstalls them, but for Python, which other software may use by then, with the configuration Racksail wrote and the Linux users and groups made for share users, and deletes the shares, share users and groups with the shares' data unless you choose to keep them. Kept share users and groups get their Linux users and groups again, and kept shares their files, when the module is added again.
