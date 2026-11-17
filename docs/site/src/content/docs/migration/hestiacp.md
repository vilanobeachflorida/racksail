---
title: "From HestiaCP and VestaCP"
description: "Import HestiaCP and VestaCP users with their sites, mail, databases and DNS."
---

Racksail imports a HestiaCP or VestaCP user from the backup the panel makes of it: the user's package, web domains, databases, mail, DNS zones, cron jobs, certificates and FTP users, read from the settings the backup keeps and copied out of the archives inside it. Nothing on the old server is touched, and it doesn't need to be reachable. See [Moving to Racksail](../overview/) for the steps every migration goes through.

## Get the backup

Make a backup of the user on the panel, under **Backups**, or with `v-backup-user <user>` as root, and choose **HestiaCP or VestaCP** when you start the migration. Then either:

- **Upload it**: choose the file, such as `acme.2026-11-01_03-15-42.tar`, on the migration's screen. It goes up in pieces of 8 MiB, so an upload cut off carries on where it stopped.
- **Fetch it over HTTPS**: give the address the backup can be downloaded from, such as a bucket the panel's backups go to, with its SHA-256 if you have it and a token if the address needs one.

Upload the `.tar` file as the panel wrote it. A backup holds one user: make one migration per user, or one per backup. A file that isn't a backup of a user, with neither `hestia/user.conf` nor `vesta/user.conf` in it, is refused before anything else is read.

## What comes over

| In the backup | Here |
|---|---|
| The user | An account, under the user's name when it is a valid account name, which you can change in the plan, with a user for its owner who gets the panel's emails at the user's contact address |
| Its package | A plan, with its limits on web domains, mail domains, mailboxes, databases, disk space and bandwidth, and shell access when the user had a shell |
| Web domains | Sites, with their aliases and document roots, a custom document root included |
| PHP versions | Each site's PHP version, from HestiaCP's PHP-FPM backend, such as `PHP-8_2`, or the PHP-FPM socket of its web server's settings |
| Databases | MariaDB, MySQL and PostgreSQL databases with their dumps, each with its user, grant and password hash |
| Mail domains and accounts | Mail domains with their catch-alls, mailboxes with their mail, quotas and password hashes, and their aliases |
| Automatic replies | Automatic replies, with the text the panel kept |
| DNS domains | Zones with their records while the [DNS](../../modules/dns/) module is on, the records that pointed at the old server pointing here; the SOA and the apex's name servers are this server's own |
| Cron jobs | Scheduled jobs, of the site whose files or address they use |

Passwords keep working: mailboxes and database users come over with the hashes the panel keeps, such as `{SHA512-CRYPT}`, `{MD5}` and MySQL's `*` hashes. A hash Racksail can't use, such as MySQL 8's `caching_sha2_password`, is listed in the plan, and its owner sets a new password.

The scan reads the certificates still valid too, with their keys, and the plan lists them, but they stay behind while no module here imports them, and the plan says so: Racksail issues certificates for the sites itself once their domains point here. FTP users come over as SFTP users with the same passwords, since Racksail doesn't serve FTP, each kept to the folder its site's files go in: the plan says which.

## What the plan tells you

- **Sites Apache served.** A HestiaCP or VestaCP server with Apache behind nginx reads each site's `.htaccess` files, and those stay inside the archive of the domain's files, where a scan doesn't read them. Those sites run on the Apache-compatible stack, and the plan says so: move one to the native stack once you have checked its `.htaccess` files. Sites nginx served alone run on the native stack.
- **What doesn't come over as it was.** Forwards of mailboxes, a domain's redirect, a password protecting a whole domain, settings added to a domain's web server by hand, such as `nginx.conf_custom`, and HTTPS served from a separate `public_shtml` are each listed with the item they belong to, to set up again here.
- **DNSSEC.** A zone the panel signed comes over unsigned. Remove its DS record at the registrar before its name servers change, or resolvers refuse the zone.
- **DKIM.** A mail domain's DKIM key stays behind. Publish the record of the key it gets here before mail goes out from this server.
- **Cron jobs.** Suspended jobs and the panel's own, which run its commands, stay behind. Jobs that name paths under `/home/<user>` run in the account's own directory here, so check their commands.
- **Suspended items.** A suspended user, site, mailbox or database comes over in use, and the plan says so.
- **Records the archive can't carry**, such as `HINFO`, and records that can't be read are listed and left out. Suspended records are left out too, as the panel left them out of the zone it served.
- **Expired certificates** stay behind.

## Where the data comes from

The backup is a tar of the user's settings with an archive inside for each web domain's files, `web/<domain>/domain_data.tar.zst`, one for each mail domain's mailboxes, `mail/<domain>/accounts.tar.zst`, and a compressed dump of each database, `db/<database>/<database>.mysql.sql.zst`. VestaCP compresses them with gzip, as `.tar.gz` and `.sql.gz`. The migration takes each archive out once, copies what belongs to each item out of it, and removes it.

- Site files from the folder of the document root, `public_html` or a custom document root, inside the archive of the domain's files. When the document root is a `public`, `web` or `htdocs` folder, its parent comes over with it, as Laravel's does. A site whose document root is in another domain's folder gets its files from that domain's archive, and is left out of that domain's copy. What the backup keeps beside the document root, such as `private`, `cgi-bin` and `document_errors`, and the copies of the rest of the user's home in `user_dir`, SSH keys included, stay in the backup.
- Databases from their dumps, decompressed as they are taken out. The first lines of each dump say the engine and version it came from, such as MariaDB 10.11; a dump too large to read whole for them is taken for MariaDB, the engine HestiaCP installs.
- Mail from each account's Maildir in the archive of its domain's mailboxes, its folders included.
- Zones from the records the panel keeps, written as it writes them for BIND, or from the zone file in the backup when the records can't be read.

## Switching

The migration doesn't reach the old server, so it can't change the zones there: leave **Change the zones on the old server too** off in the switch settings. **Prepare the switch** lists the domains whose TTLs to lower where their DNS is hosted, such as the panel's own DNS, and **Switch to this server** lists the records to change there, the names mail goes to among them. Mail that reaches the old server after the backup was made stays there, so make the backup, and import it, shortly before you switch.
