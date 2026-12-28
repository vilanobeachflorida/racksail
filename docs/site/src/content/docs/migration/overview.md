---
title: "Moving to Racksail"
description: "How migrations work: plans, copies, previews, the switch and rolling back."
---

A migration moves what another server keeps, its accounts, sites, databases, mail and DNS, to this one in steps you can check and undo. The old server keeps serving everything until you switch, and the migration only reads it, unless you let the switch change its zones.

Turn on the [Migration](../../modules/migration/) module, then open **Migrations → Start a migration**.

## Before you start

- Know how this server reaches the old one. Each source is reached in the ways its guide says: over SSH, signing in with a password or a private key without a passphrase; from a backup archive you upload; from an archive this server fetches over HTTPS; through the old panel's HTTPS API with a token; or from the old server's disk or a share mounted on this server, below `/mnt` or `/media`.
- Turn on the modules that keep what comes over: usually [Web hosting](../../modules/web/), [Databases](../../modules/databases/) and [Mail](../../modules/mail/), with [Hosting business](../../modules/hosting/) for plans and [DNS](../../modules/dns/) for zones. The plan says which are needed.
- Make sure this server has room: the data is copied once into the migration's staging directory, `/srv/racksail/migration`, and once where it is imported, until the migration finishes. Copies and imports that wouldn't fit, with a twentieth of the disk and at least 1 GiB kept free for the server, are refused before they start, and a copy of files that would grow past that room as it goes, as one of a site that grew since the scan, stops before the file that would take it past.

## 1. Connect

Choose the kind of server, then how this server reaches it, when it can be reached in more than one way, and fill in what the screen asks for. Passwords, tokens, keys and passphrases are kept as the migration's secrets: they never show again, and nothing reads them back.

- **Over SSH**: give the server's name or address, its SSH port, the user and the password or key, then **Look up its host key**. Compare the fingerprint with what the old server shows, for example with `ssh-keygen -l -f /etc/ssh/ssh_host_ed25519_key.pub` there, and choose the one that matches. Every connection afterwards refuses a server that answers with another key.
- **From an uploaded archive**: choose the backup file, a `.tar`, `.tar.gz`, `.tgz`, `.tar.zst` or `.zip` of up to 1 TiB, and create the migration. The file goes up from the migration's screen in pieces of 8 MiB, with its progress shown under **Archive**; if the upload is cut off, for example by leaving the screen, choose the same file there again and **Carry on** sends only the pieces that are missing. Give its SHA-256 to have it checked once it is all there. Nothing is read from it until it is, and **Scan the source** waits for it.
- **From an archive over HTTPS**: give its address, and the token the server wants, sent as `Authorization: Bearer` unless you name another header. Give the SHA-256 of the server's certificate when no authority signed it, and the archive's SHA-256 to have it checked. A download cut off carries on where it stopped at the next scan, as long as the server says the archive is still the one it began with, or the SHA-256 you gave tells; a new backup at the same address is fetched from the beginning instead.
- **Through an HTTPS API**: give the API's address and its token, with the certificate's SHA-256 when no authority signed it.
- **From a mounted directory**: mount the old server's disk, or a share of it, below `/mnt` or `/media` on this server, read-only if you can, and give that directory. The migration never follows a link out of it and never writes to it.

Addresses are checked before anything connects: a migration never connects to this server itself, a loopback or link-local address, or one of this server's own addresses.

## 2. Scan and read the plan

**Scan the source** reads what the server holds, changing nothing there, and makes the plan:

- every account, with the name it gets here, which you can change, and whether it comes over;
- what to know first: names that are taken or aren't valid account names, which block the copy until you change them; password hashes that can't come over, whose owners set new passwords; sites that need the Apache-compatible stack because of their `.htaccess` files, and the password files of their protected directories; modules that are off; and what nothing here imports;
- the modules that keep what comes over, and how much data comes over;
- what can't be copied here, item by item: the old server would bring it in a way this server can't, such as files on the old server's disks while the [Storage](../../modules/storage/) module is off. Those stay behind, and the items come over without them.

Change the names and the accounts that come over, untick single items that stay behind, give domains other names here, and choose the reseller the accounts go to and the plans here they go on instead of copies of the old server's, then **Save the choices**. Scan again whenever the old server changed.

## 3. Copy the data

**Copy the data** copies each site's files and each mailbox with rsync, and each database with `mysqldump` or `pg_dump` on the old server, into the staging directory, and keeps the password hashes the items need as the migration's own secret. From an archive it takes each item's data out in one pass, stopping at an entry that would land outside where it goes and at an archive that expands past the room the migration has, and leaving out links that lead outside and devices; from a mounted directory it copies the files without following links. Files the old server keeps on its disks, once they are moved into this one, are read where they are: the [Storage](../../modules/storage/) module takes the disks in read-only, and what stays on them comes over in place, with the pool kept read-only until the migration finishes. The old server is then read once more, as its disks say more than its settings did, so read the plan again before you import. **Copies** lists every piece with its size and when it was copied. Copy again as often as you like: only what changed comes over. To spare the old server, give the migration a bandwidth cap on the **Copies** tab: it caps each copy of files and each database dump, though not mail copied over IMAP.

## 4. Import

**Import the accounts** previews one change with every account, plan, site, database, mailbox and zone it makes, and a user for each account's owner when the old server has the owner's email. Applying it makes them, then a job puts the data in place: files copied into each site, dumps loaded and mail imported, messages the mailbox has already left out. Sites and apps start once that is done, each with the data it had. The preview can be applied later from **Changes** too; the migration notices and puts the data in place all the same. Accounts that are already imported aren't imported again, so you can import some accounts now and the rest later.

An import that stops part way, as when the disk fills up, keeps what it made and says why it stopped. **Try the import again** goes on from there once that is fixed, and **Roll back** removes what it made.

A home server such as [Unraid](../unraid/) has no accounts, so its step is **Import what comes over**: one change, previewed the same way, with the server's own items, its shares and their users, apps and virtual machines, whose data a job then puts in place. It has no domains to switch either, so what follows is **Finish**.

Zones come over with the records that pointed at the old server pointing here, and with SPF policies that let this server send the domains' mail, so they are ready once the domains are delegated to this server. A domain whose mail comes over gets its mail records from [Mail](../../modules/mail/) instead of the old server's, one of each.

## 5. Check the previews

**Previews** lists an address for every imported site, under this server's own name. It shows the site from this server, as it will be once its domain moves, with the links, redirects and cookies it answers with rewritten to the preview's names, so you stay on this server as you click around. Search engines are told not to list previews.

## 6. Switch

A day or so before, **Prepare the switch**. When the migration may change the old server's zones, it lowers the TTLs of the domains' records there to the TTL in the switch settings, 300 seconds when left out, and the screen says when resolvers have forgotten the old TTLs. Otherwise nothing changes anywhere, and the screen lists the domains whose TTLs to lower where their DNS is hosted; switch once the TTLs they had before have passed.

**Switch to this server** copies what changed once more and puts it in place, then:

- with **Change the zones on the old server too**, points the names that pointed at the old server here, on the old server's own zones, along with the SPF policies that named it, so visitors and mail come here even before the domains' name servers change;
- lists the name servers to delegate the domains to at their registrar, for the zones this server serves, with any records those zones don't have yet;
- lists the records to change by hand where neither server serves a domain: the sites' names and the names the domains' mail goes to, pointing here, the SPF policies with this server's addresses in place of the old server's, and the records to remove that would still lead to the old server, such as an IPv6 address when this server has none.

Mail sent while the records move may still reach the old server. **Catch up mail** copies the mailboxes again and adds what arrived since; run it until nothing new comes.

## 7. Finish or roll back

**Finish** takes the previews down and deletes the copies in the staging directory, with an uploaded or fetched archive; everything imported stays. Disks taken in for the migration alone are let go, and a pool of the old server's taken in to keep becomes the server's own, which you can make writable from its page in [Storage](../../modules/storage/). **Roll back** undoes the imports, which removes the accounts and everything they got, and puts back the zones the migration changed on the old server, exactly as they were, with a newer serial. From a home server it removes the shares, apps and virtual machines it made, and files on disks that came over in place stay on them.

## Guides

- [From CentOS Web Panel](../cwp/)
- [From any server over SSH](../ssh/)
- [From cPanel](../cpanel/), [From Plesk](../plesk/), [From DirectAdmin](../directadmin/), [From HestiaCP and VestaCP](../hestiacp/) and [From Unraid](../unraid/)
