---
title: "From any server over SSH"
description: "Copy sites, databases and files from any Linux server you can reach over SSH."
---

When the old server runs no panel Racksail reads, or one it doesn't read yet, the **Any server over SSH** source copies what you point it at: directories that become sites, MariaDB, MySQL and PostgreSQL databases, and mailboxes from the server's IMAP. Everything goes into one account. See [Moving to Racksail](../overview/) for the steps every migration goes through.

## Connect and look around

Choose **Any server over SSH**, and sign in as a user that can read the sites' directories and dump the databases, usually `root`. **Scan the source** then looks for what could come over:

- directories in `/var/www`, `/srv/www`, `/srv/http` and `/usr/share/nginx`, and the `public_html`, `www`, `htdocs` and `web` directories in users' homes, with their sizes, the domain their names suggest, and whether they run PHP;
- the databases of the server's MariaDB or MySQL, which `mysql` reads with root's own settings, and of its PostgreSQL, which `psql` reads as `postgres`.

## Map what comes over

The **Mapping** tab lists what the scan found:

- **Account name** is the account everything goes into; the plan lets you name it here.
- Tick each directory that is a site, and give its domain, its document root within the directory, such as `public` for Laravel, and what runs it.
- Tick the databases that come over. MariaDB and MySQL users with grants on them come over too, with their password hashes.
- For mail, give the IMAP server and, in **Mailboxes**, one mailbox a line: its address, then its password. The passwords are kept as the migration's own secret, and the mailboxes get them here too, so mail clients only need the new server's name.

**Save the mapping**, then **Scan the source** again: the plan now has the account with its sites, databases and mailboxes, and says what to know first.

## Copying

Sites' directories come over with rsync, links that stay inside them kept and devices left out. Databases are dumped on the old server with `mysqldump --single-transaction`, or `pg_dump` run as `postgres`, and loaded here. Mail is copied from the IMAP server with `mbsync`, folder by folder, deleting nothing on either side; copying again only brings what arrived since. Give the IMAP server by the name its certificate has: the certificate is checked against it.

## Switching

This source keeps no zones, so the switch lists the records to change where the domains' DNS is hosted, or the name servers to delegate to when this server's [DNS](../../modules/dns/) module serves their zones.
