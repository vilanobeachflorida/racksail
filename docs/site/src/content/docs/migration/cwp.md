---
title: "From CentOS Web Panel"
description: "Import CWP accounts with their sites, mail, databases and DNS."
---

Racksail reads a CentOS Web Panel server live over SSH: its accounts with everything they have, from CWP's own database tables and the files its Apache, BIND, Postfix, Pure-FTPd and cron keep. Nothing changes on the CWP server while it is read. See [Moving to Racksail](../overview/) for the steps every migration goes through.

## Connect as root

Choose **CentOS Web Panel** when you start the migration, and sign in as `root`, with its password or a key in root's `authorized_keys`. Root reads CWP's MariaDB tables with the password CWP keeps in `/root/.my.cnf`, and everything else CWP keeps. A server without CWP's files is refused before anything else is read.

## What comes over

| On CWP | Here |
|---|---|
| Accounts | Accounts, under the same name when it is a valid account name, which you can change in the plan, each with a user for its owner who signs in with the account's name and gets the panel's emails at the account's email |
| Packages | Plans, with their limits on sites, mailboxes, databases and disk space |
| Main domains, addon domains and subdomains | Sites, with their aliases and document roots from Apache's virtual hosts |
| PHP versions | Each site's PHP version, from the PHP-FPM handler of its virtual host, or the server's default PHP |
| `.htaccess` files | The native stack, or the Apache-compatible stack when they need Apache, with the password files of protected directories |
| Databases and their users | Databases, and users with their hosts, grants and password hashes |
| Mail domains, mailboxes, aliases, forwarders and catch-alls | The same, with the mailboxes' mail and password hashes |
| Automatic replies | Automatic replies, with their subjects, text and dates |
| DNS zones | Zones with their records while the [DNS](../../modules/dns/) module is on, the records that pointed at the CWP server pointing here; the SOA and the apex's name servers are this server's own |
| Cron jobs | Scheduled jobs of the sites whose files they run, from each account's crontab |
| SSL certificates and keys | [Uploaded certificates](../../modules/web/#uploaded-certificates) of the accounts, from `/etc/pki/tls`, with the authorities of their bundles, each serving its site's names until it expires |
| FTP users | SFTP users while the [Files](../../modules/files/) module is on, since Racksail doesn't serve FTP, each kept to the folder of the account's files it was kept to on CWP |

Passwords keep working: mailboxes, database users and FTP users come over with the hashes CWP and Pure-FTPd keep, written as `{SHA512-CRYPT}`, `{MD5-CRYPT}` and the like. A hash Racksail can't use is listed in the plan, and its owner sets a new password.

Certificates come over while they are valid, so the sites keep theirs through the switch; one that expired stays behind, and the plan says so. The edge gets certificates of its own for the sites' names once a certificate that came over expires or is deleted.

## What the plan tells you

- **Sites that need Apache.** Each site's `.htaccess` files are read: WordPress's rules, Laravel's, a redirect to HTTPS, caching and compression are what the native stack does anyway, so those sites run natively. A rewrite of its own, a password-protected directory, `<Files>` rules or headers put the site on the Apache-compatible stack, and the plan shows the line that did it. `php_value` lines are PHP settings to set in the site's settings.
- **Cron jobs.** Jobs that name paths under `/home/<account>` run in the account's own directory here, so check their commands. `@reboot` lines and variables such as `MAILTO` don't come over.
- **FTP users.** Each FTP user is listed with the folder it is kept to. The sites' files are in folders of their own here, so check that the folder still holds what the user should reach.
- **What stays behind.** Items no module here imports, such as DNS zones while the DNS module is off, are listed with their type.
- **Owners.** An account whose owner's username is taken here comes over without a user for its owner, and the plan says so.
- **Mailbox forwards.** A mailbox that forwards its mail comes over without the forward, and the plan lists where it went, to set up again in the mailbox's settings.
- **Mail that was turned off.** Mail domains and mailboxes CWP had turned off come over receiving mail, and the plan says which.
- **What belongs to no account.** A database or database user whose name doesn't start with an account's name and an underscore, such as one made by hand as root, and a mail domain no account has stay behind, and the plan lists them for you to copy or set up by hand.
- **Records outside a zone**, and record types the archive doesn't carry, such as `HINFO`, are listed and left out.

A site whose document root is inside another's, such as a subdomain in `public_html/shop`, is copied as a site of its own and left out of the other's copy.

A site whose document root isn't within its account's home, `/home/<account>`, once every link on the way is followed, comes over without its files, and the plan says so: copy them by hand. Racksail only copies what an account keeps in its own home, so an account can't have files of another, or of the server's, come over as its own.

## Where the data comes from

- Site files from each document root: `/home/<account>/public_html` for the main domain, and the path CWP keeps for addon domains and subdomains. When the document root is a `public`, `web`, `htdocs`, `www`, `html` or `webroot` directory, its parent comes over with it, as Laravel's does. They are read as the account's own user, never as root, so a link the account makes after the scan leads nowhere the account couldn't read anyway. A file in a site that only root reads, such as a backup root left there, stays behind, and the **Copies** tab says how many did: copy those by hand if the site needs them.
- Databases with `mysqldump --single-transaction` on the CWP server, so tables stay consistent without locking them.
- Mail from `/var/vmail/<domain>/<mailbox>`, as Maildir. A mailbox without one there, as before mail first comes to it, comes over empty, and the plan says so.
- Password files of protected directories that their `.htaccess` lines name within the account's home, such as `/home/<account>/.htpasswds`, read as the account's own user, so a file only root reads stays behind, and none through a link that leads out of the home. Each copy is checked to be a password file, lines of `user:hash`, `user:realm:hash` for digest authentication or `group: members` for a group file, of up to 256 KiB, before it goes in the account's `.htpasswds` directory. The plan lists the others for you to copy and set by hand: files outside the home, files named by a path only the old server's Apache resolves, and those beyond a site's first 20.

## Switching with CWP's DNS

While the domains' name servers are still CWP's, turn on **Change the zones on the old server too** in the switch settings. **Prepare the switch** then rewrites each zone the scan found, in its file `/var/named/<domain>.db`, with lower TTLs and has BIND reload it, and **Switch to this server** points the names that pointed at the CWP server here. Each zone is written to a file beside it and moved into place, so BIND never reads half of one. Every record is kept, whatever its type, and the serial moves on. Only a zone's own file is written, named after the zone, and never BIND's configuration or keys, such as `named.conf` or `rndc.key`. **Roll back** puts each zone back as it was.

With the setting off, nothing on the CWP server changes: preparing lists the domains whose TTLs to lower where their DNS is hosted, and the switch lists the records to change there, the names mail goes to among them.
