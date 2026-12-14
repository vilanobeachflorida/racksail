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
| Web domains | Sites, with their aliases, wildcards such as `*.example.com` included, and document roots, a custom document root included |
| PHP versions | Each site's PHP version, from HestiaCP's PHP-FPM backend, such as `PHP-8_2`, or the PHP-FPM socket of its web server's settings |
| Databases | MariaDB, MySQL and PostgreSQL databases with their dumps, each with its user, grant and password hash |
| Mail domains and accounts | Mail domains with their catch-alls, mailboxes with their mail, quotas and password hashes, and their aliases |
| Automatic replies | Automatic replies, with the text the panel kept |
| DNS domains | Zones with their records while the [DNS](../../modules/dns/) module is on, the records that pointed at the old server pointing here; the SOA and the apex's name servers are this server's own |
| Cron jobs | Scheduled jobs, of the site whose files or address they use |
| SSL certificates | [Uploaded certificates](../../modules/web/#uploaded-certificates) of the account, with their keys and chains, each serving its site's names until it expires |

Passwords keep working: mailboxes and database users come over with the hashes the panel keeps, such as `{SHA512-CRYPT}`, `{MD5}` and MySQL's `*` hashes. A hash Racksail can't use, such as MySQL 8's `caching_sha2_password`, is listed in the plan, and its owner sets a new password.

The plan lists the certificates still valid too, those the backup keeps with a key, and they come over with their keys, which the copy reads. The edge gets certificates of its own for the sites' names once one that came over expires or is deleted. FTP users come over as SFTP users, since Racksail doesn't serve FTP, each kept to the folder its site's files go in: the plan says which. They keep their passwords when the panel kept a hash this server's logins read, such as SHA-512 crypt or the yescrypt hashes Debian 11, Ubuntu 22.04 and later write; the plan lists those that come over without one, to be given a new password here.

## What the plan tells you

- **Sites Apache served.** A HestiaCP or VestaCP server with Apache behind nginx reads each site's `.htaccess` files, which are in the archive of the domain's files. The scan reads them out of archives of up to 32 MiB, and of up to 256 MiB of them in all. A site whose `.htaccess` files say something only Apache does, such as a rewrite of its own, runs on the Apache-compatible stack, and the plan lists the lines that do; one whose files say only what the native stack does anyway, such as a front controller, runs on the native stack. PHP settings the files set, which PHP-FPM doesn't read there, are listed to set in the site's PHP settings. A site whose archive the scan didn't read runs on the native stack, and the plan says so: check its `.htaccess` files once its files are copied, and move it to the Apache-compatible stack if they say things only Apache does. Sites nginx served alone run on the native stack, as nothing read their `.htaccess` files there.
- **What the backup's exclusions kept out.** The panel's backup exclusions keep domains, databases, paths of a domain's files and mail accounts out of the backups it makes, and the backup keeps the list. The plan says what they kept out: the domains and databases the backup doesn't have, the paths of a site's files that don't come over, and the mailboxes whose mail isn't in the backup, which come over without it, as do the mailboxes of a mail domain the backup has no archive of. Make the backup again without those exclusions to bring them over.
- **What doesn't come over as it was.** Forwards of mailboxes, a domain's redirect, a password protecting a whole domain, settings added to a domain's web server by hand, such as `nginx.conf_custom`, HTTPS served from a separate `public_shtml` and aliases that aren't domain names are each listed with the item they belong to, to set up again here: a domain's first ten aliases that aren't domain names by name, and how many more it has. A site answers on 100 aliases at most, so the plan names the first of a domain's further aliases, which don't come over.
- **Large backups.** The scan lists an archive's first 100,000 entries, and what comes after them doesn't come over. It reads up to 32 MiB of the backup's settings files, each of up to 4 MiB: the user's, its domains' and its databases' first, then the sites' server settings, the zone files, the certificates and the automatic replies. The plan lists those it didn't read, whose settings don't come over.
- **DNSSEC.** A zone the panel signed comes over unsigned. Remove its DS record at the registrar before its name servers change, or resolvers refuse the zone.
- **DKIM.** A mail domain's DKIM key stays behind. Publish the record of the key it gets here before mail goes out from this server.
- **Cron jobs.** Suspended jobs and the panel's own, which run its commands, stay behind. Jobs that name paths under `/home/<user>` run in the account's own directory here, so check their commands.
- **Suspended items.** A suspended user, site, mailbox or database comes over in use, and the plan says so.
- **Records the archive can't carry**, such as `HINFO`, and records that can't be read are listed and left out. Suspended records are left out too, as the panel left them out of the zone it served.
- **Expired certificates** stay behind.

## Where the data comes from

The backup is a tar of the user's settings with an archive inside for each web domain's files, `web/<domain>/domain_data.tar.zst`, one for each mail domain's mailboxes, `mail/<domain>/accounts.tar.zst`, and a compressed dump of each database, `db/<database>/<database>.mysql.sql.zst`. VestaCP compresses them with gzip, as `.tar.gz` and `.sql.gz`. The migration takes each archive out once, copies what belongs to each item out of it, and removes it.

- Site files from the folder of the document root, `public_html` or a custom document root, inside the archive of the domain's files. When the document root is a `public`, `web`, `htdocs`, `www`, `html` or `webroot` folder, its parent comes over with it, as Laravel's does. A site whose document root is in another domain's folder gets its files from that domain's archive, and that domain's copy leaves the folder out while both come over; when the site isn't chosen, the folder comes over with the other domain's files. What the backup keeps beside the document root, such as `private`, `cgi-bin` and `document_errors`, and the copies of the rest of the user's home in `user_dir`, SSH keys included, stay in the backup.
- Databases from their dumps, decompressed as they are taken out. The first lines of each dump of up to 8 MiB say the engine and version it came from, such as MariaDB 10.11; a larger dump is taken for the engine the panel's settings name: MariaDB, which HestiaCP installs, for a MySQL database, and PostgreSQL for a PostgreSQL one.
- Mail from each account's Maildir in the archive of its domain's mailboxes, its folders included.
- Zones from the records the panel keeps, written as it writes them for BIND, or from the zone file in the backup when the records can't be read.

## Switching

The migration doesn't reach the old server, so it can't change the zones there: leave **Change the zones on the old server too** off in the switch settings. **Prepare the switch** lists the domains whose TTLs to lower where their DNS is hosted, such as the panel's own DNS, and **Switch to this server** lists the records to change there, the names mail goes to among them. Mail that reaches the old server after the backup was made stays there, so make the backup, and import it, shortly before you switch.
