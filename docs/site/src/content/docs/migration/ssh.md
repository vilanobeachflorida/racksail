---
title: "From any server over SSH"
description: "Copy sites, databases and files from any Linux server you can reach over SSH."
---

When the old server runs no panel Racksail reads, or one it doesn't read yet, the **Any server over SSH** source copies what you point it at: directories that become sites, MariaDB, MySQL and PostgreSQL databases, and mailboxes from the server's IMAP. Everything goes into one account. See [Moving to Racksail](../overview/) for the steps every migration goes through.

## Connect and look around

Choose **Any server over SSH**, and sign in as a user that can read the sites' directories and dump the databases, usually `root`. **Scan the source** then looks for what could come over:

- directories in `/var/www`, `/srv/www`, `/srv/http` and `/usr/share/nginx`, and the `public_html`, `www`, `htdocs` and `web` directories in users' homes, with their sizes, who their files would be read as, the domain their names suggest, and whether they run PHP; a site anywhere else is added on the mapping screen by its path;
- the databases of the server's MariaDB or MySQL, which `mysql` reads with root's own settings, and of its PostgreSQL, which `psql` reads as `postgres`.

## Map what comes over

The **Mapping** tab lists what the scan found:

- **Account name** is the account everything goes into; the plan lets you name it here. **Owner's email** gives the account a user for its owner, who signs in with the account's name.
- Tick each directory that is a site, or add any other directory by its full path under **Add a directory**. Give each its domain, its other names apart by spaces, such as `www.example.com`, its document root within the directory, such as `public` for Laravel, what runs it and the version, the patterns of what isn't copied, such as `cache/`, one a line, the user its files are read as under **Read as**, and the databases it uses.
- Tick the databases that come over. MariaDB and MySQL users with grants on them come over too, with their password hashes. So do the PostgreSQL roles that sign in and own a database that comes over or were granted something in it, with their password hashes: the owner may do anything with it here, and a role may read and write, or only read, as its grants on the database's tables let it there. Grants on single tables and columns, and roles that don't sign in, stay behind; set those by hand.
- For mail, give the IMAP server, then add each mailbox with its address, the user it signs in as when that isn't the address, and its password. Passwords are kept as the migration's own secret and never shown again: a mailbox whose password was typed before says so, and leaving its field empty keeps it. The mailboxes get the same passwords here, kept as Argon2id hashes, so mail clients only need the new server's name.

**Save the mapping**, then **Scan the source** again: the plan now has the account with its sites, databases and mailboxes, and says what to know first.

## Copying

Sites' directories come over with rsync, links that stay inside them kept and devices left out. Each is read on the old server as one user, through `runuser` when you signed in as `root`, so that no link someone makes there leads the copy to files that user couldn't read: the user under **Read as**, or else whoever owns the first directory on the way to it that isn't root's, such as `deploy` for `/var/www/example.com` when `deploy` owns it. A directory that is root's all the way is read as the one user who owns or may change directories in it, such as `www-data` for a WordPress whose `wp-content` is `www-data`'s, and as root when there is none. When a directory of root's on the way can be changed by others, such as a `/var/www` everyone may write to, or directories in it are several users', nobody could be trusted with all of it, so the site doesn't come over until you choose who reads it, and the plan says so. The mapping screen says who each directory would be read as. Files the reading user can't read stay behind, and the **Copies** tab says how many: give them to that user on the old server, or choose another, and copy again. Signed in as another user than `root`, the migration reads only as that user, so a site that would be read as someone else doesn't come over until you sign in as `root` or choose that user under **Read as**. The password files a site's `.htaccess` files name come over when they are inside the site's directory, through no link that leads out of it, and the plan lists the others for you to copy and set by hand. Databases are dumped on the old server with `mysqldump --single-transaction`, or `pg_dump` run as `postgres` without owners or grants, which the roles that come over bring instead, and loaded here. Mail is copied from the IMAP server with `mbsync`, folder by folder, deleting nothing on either side; copying again only brings what arrived since. Give the IMAP server by the name its certificate has: the migration reads the certificate the server shows at the address it checked, checks it against the name, and has `mbsync` trust only that certificate at that address.

## Switching

This source keeps no zones, so preparing the switch lists the domains whose TTLs to lower where their DNS is hosted, and the switch lists the records to change there: each site's names pointing here, and an MX record for each mail domain naming this server. When this server's [DNS](../../modules/dns/) module serves a domain's zone, it lists the name servers to delegate to instead, and the records the zone here doesn't have yet.
