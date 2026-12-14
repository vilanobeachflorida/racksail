---
title: "From cPanel"
description: "Import cPanel accounts with their sites, mail, databases and DNS."
---

Racksail imports cPanel accounts from the archives cPanel makes of them: the `cpmove-<account>.tar.gz` files that WHM's transfers and `pkgacct` write, and the full backups an account makes from cPanel's **Backup** page, named `backup-<date>_<account>.tar.gz`. It reads an archive you upload or one it fetches, or has a whole server's accounts packed and copied through WHM. Nothing in the accounts changes on the old server. See [Moving to Racksail](../overview/) for the steps every migration goes through.

## Three ways to reach the archives

Choose **cPanel** when you start the migration, then how this server reaches the archives:

- **From an archive you upload**: an archive from your computer. One archive may hold several accounts' `cpmove-<account>` directories; each comes over as an account.
- **From an archive over HTTPS**: an archive this server fetches from an address you give, such as a backup kept on another server.
- **Through its HTTPS API**: a whole cPanel server, live, through WHM's API and SSH, as the next section describes.

An archive without an account's `cp/<account>` file is refused before anything else is read. An archive is read where it is: the scan unpacks nothing. When `pkgacct` packed the account's home in `homedir.tar` within the archive, each copy of the data takes `homedir.tar` out into the staging directory while the files and mail are copied out of it, and deletes it once they are, so a copy needs room for the home once more while it runs.

## A whole server through WHM

For **Through its HTTPS API**, give:

- **Address**: WHM's, such as `https://cpanel.example.net:2087`. An address that ends in `/json-api/`, as cPanel's own examples give it, works too.
- **Token**: an API token of root's, made in WHM's **Manage API Tokens**. Leave **Header** and **Before the token** as they come: WHM takes root's token after `whm root:` in the `Authorization` header, which is what Racksail sends then.
- **Certificate's SHA-256**, when no authority signed WHM's certificate, as on many new servers.
- **SSH host key**: the SHA256 fingerprint of the server's SSH host key, as `ssh-keygen -l` prints it, since the server is read and the archives are copied over SSH.
- **SSH port**, 22 when left out, and **SSH user**, root when left out, with the user's **SSH password**, or an **SSH private key** without a passphrase whose public key is in the user's `authorized_keys`. Sign in as root: reading the accounts' homes, MySQL and the archives pkgacct leaves in `/home` takes root.

Racksail lists the accounts and packages through WHM's API. The scan then reads only what the plan needs, a few accounts at a time, rather than packing whole accounts, which takes hours on a large server:

- `pkgacct` packs each account's settings alone, without its home and its databases, through WHM's `start_background_pkgacct`, at a low priority so the server's sites stay responsive and without the account's access logs and bandwidth data. The settings are copied over SSH into the migration's staging directory.
- The account's home is read on the server, over SSH: its mail settings in `etc/<domain>/`, its automatic replies and its sites' `.htaccess` files, and what its sites and mailboxes take, as `du` sizes them. What the home's files hold is read from the home down without following a link inside it, so a link an account makes to a file only root may read isn't read through. A directory of the home that can't be read, as on a failing disk or a network mount gone stale, is named in the plan, which may then be missing what is in it or give the account less room than it takes; one the home doesn't have, such as `.autorespond/` for an account without automatic replies, is no trouble.
- The databases WHM's `list_mysql_databases_and_users` says are the account's come with their sizes, users, grants and password hashes from MySQL's own tables, which root reads. PostgreSQL databases named after the account are listed in the plan.

WHM's `get_pkgacct_session_state` says when pkgacct is done, or that it failed, which leaves the account out at once with the last line pkgacct printed; on a WHM too old to say, pkgacct's log tells when it is done. Either way, a pkgacct that prints nothing for an hour, and writes nothing in the last half of it, is taken to have stopped, as one stuck on a hung mount or on MySQL runs all the same, and pkgacct is given 15 minutes to pack an account's settings.

pkgacct writes each archive as `/home/cpmove-<account>.tar.gz`, outside the account's home, so it doesn't count toward the account's quota, and the SSH user copies it from there. Racksail deletes nothing on the old server, so the archives stay there, each replaced by the next pkgacct of its account. Delete them once the migration is finished.

The scan keeps each account's settings in the staging directory until the migration is finished or deleted; they take little room, and the scan checks the staging directory's disk has room for them before copying them. An account whose settings pkgacct couldn't pack, that don't fit, or whose home can't be read, is left out, and the plan says why: scan again once that is seen to. A scan that can't have any account's settings fails.

A scan keeps to its two hours however many accounts the server has: each account is packed, copied and read in one go, four at a time, and the accounts the scan isn't done with when its two hours nearly run out are left out and named in the plan, while those it read come over all the same. Each scan takes first the accounts no scan has read, then those read longest ago, so on a server too large for one scan, scanning again brings the accounts the last scan left out, and scanning until no account is left out has every account read in turn.

Each **Copy the data** has pkgacct make each chosen account's archive anew and copies it, so the last copy before the switch brings what the accounts have then. pkgacct packs the account's home only when a site, a mailbox or a password file of it is chosen, and its databases only when one of them is, so a copy of the mail alone packs no databases. Certificates come over with their keys and chains as the scan read them, from the settings it copied, so of an account whose certificates alone are chosen pkgacct packs nothing, and a certificate renewed since the scan comes over once a scan reads it. pkgacct is given 12 hours for each account. A copy is refused before it starts when the staging directory's disk has no room for the new archive, and the migration's bandwidth cap on the **Copies** tab caps copying the archives too. The data comes out of the archive where pkgacct puts it. The password hashes the migration keeps are read on the server once the copies are done, the mailboxes' from their domains' shadow files, the database users' from MySQL and the FTP accounts' from `/etc/proftpd/<account>`, so a password changed after the scan comes over as it is then.

## What comes over

| On cPanel | Here |
|---|---|
| Accounts | Accounts, under the same name, with the contact email |
| Packages | Plans, with their limits on sites, mailboxes, databases and disk space: live, WHM's packages; from an archive, each account's package with the limits its `cp/<account>` file gives and its disk quota |
| Main domains, addon domains, subdomains and parked domains | Sites, with their document roots from the account's userdata; parked domains and `www.` names are the main domain's aliases, and an addon domain keeps the subdomain cPanel made for it as an alias |
| MultiPHP versions | Each site's PHP version, such as 8.1 for `ea-php81` |
| `.htaccess` files | The native stack, or the Apache-compatible stack when they need Apache, with the password files of the directories Directory Privacy protects |
| MySQL databases and users | Databases from the archive's dumps, and users with their hosts, grants and password hashes from `mysql.sql`, those named without the account's prefix among them, or, live, from the server's MySQL |
| Mail domains and mailboxes | The same, with the mailboxes' mail, quotas and password hashes |
| Forwarders and default addresses | Aliases, and a domain's catch-all when its default address forwards to an address |
| Autoresponders | Automatic replies, with their subjects, text and dates |
| DNS zones | Zones with their records while the [DNS](../../modules/dns/) module is on, the records that pointed at the old server pointing here; the SOA and the apex's name servers are this server's own |
| SSL certificates and keys | [Uploaded certificates](../../modules/web/#uploaded-certificates) with their keys and chains, each matched with its key by its public key; of a certificate renewed beside the one it replaces, the one that lasts longest |
| Cron jobs | Scheduled jobs, from the account's crontab |
| FTP accounts | SFTP users with the same password hashes and home directories |

Passwords keep working: mailboxes, database users and FTP accounts come over with the hashes cPanel keeps, written as `{SHA512-CRYPT}` and the like. A hash Racksail can't use, such as a locked password, is listed in the plan, and its owner sets a new password.

## What the plan tells you

- **PHP versions.** A site that inherits the server's default PHP version runs this server's default; choose its version in the site's settings.
- **Sites that need Apache.** Each site's `.htaccess` files are read: WordPress's rules, Laravel's, a redirect to HTTPS, caching and compression are what the native stack does anyway, so those sites run natively. A rewrite of its own, a directory Directory Privacy protects, `<Files>` rules or headers put the site on the Apache-compatible stack, and the plan shows the line that did it. `php_value` lines are PHP settings to set in the site's settings.
- **Database grants.** A grant on a pattern of databases, such as `acme\_%`, or on a single table doesn't come over; grant it again here. PostgreSQL databases stay behind: dump them with `pg_dump` and import them by hand.
- **Mail.** What doesn't come over is listed with the address it is about:
  - forwarders to programs and files, such as `|/home/acme/bin/handler.php`, and to the server's own users;
  - a mailbox's forward of a copy of its mail, as a mailbox here keeps its mail: set the forward up again once it is imported;
  - a domain forwarded whole to another domain, and the mail filters of a domain or of a mailbox: set them up again here;
  - the account's own mailbox, `mail/` in its home, and the mail forwarders and default addresses send there: move what should stay into a mailbox that comes over before the switch;
  - automatic replies of addresses that aren't mailboxes.
- **Certificates.** Certificates without their keys, and expired ones, stay behind; the edge obtains new certificates once the domains point here.
- **Cron jobs.** Jobs that name paths under `/home/<account>` run in the account's own directory here, so check their commands. `@reboot` lines and variables such as `MAILTO` don't come over.
- **FTP accounts.** Racksail doesn't serve FTP, so FTP accounts come over as SFTP users where a module here takes them. An FTP account kept to a directory outside its account's home stays behind.
- **Suspended accounts** come over active; suspend them here if they should stay so.
- **Accounts left out.** An account whose archive can't be read, and, live, one whose settings pkgacct couldn't pack or don't fit, whose home can't be read on the server, or that the scan's two hours ran out before it was done with, is left out with why, and the others come over all the same. The next scan starts with the accounts the last one's two hours ran out on.
- **Very large archives.** An archive of more than 100,000 files, or a `homedir.tar` of more, is listed only that far. The account's settings and its domains' mailboxes are read by their names all the same, and what is found comes over whole, but sizes may be short, and what only the listing finds may be missing: certificates, databases no grant names, `.htaccess` files below a site's document root and the mailboxes of domains the account no longer has. The plan says so.
- **Records outside a zone**, and record types the archive doesn't carry, such as `HINFO`, are listed and left out.

A site whose document root is inside another's, such as a subdomain in `public_html/shop`, is copied as a site of its own and left out of the other's copy. When a document root is a `public`, `web`, `htdocs` or `webroot` directory, its parent comes over with it, as a Laravel app's does.

A site whose document root isn't within its account's home comes over without its files, and the plan says so: copy them by hand.

## Where the data comes from

Everything comes from the account's archive. Live, the scan reads the home's mail settings, automatic replies and `.htaccess` files and the databases on the server instead, and the data comes from the archives the copies have pkgacct make, but for certificates and their keys, which come from the settings the scan copied:

- Site files and mail from the account's home directory, which `pkgacct` packs in `homedir.tar` within the archive and cPanel's own backups keep under `homedir/`. Mail is in `mail/<domain>/<mailbox>`, as Maildir, and the mailboxes' passwords, quotas and filters in `etc/<domain>/`.
- Databases from the dumps in `mysql/`, and their users and grants from `mysql.sql`.
- Zones from `dnszones/`, forwarders from `va/`, certificates and keys from `sslcerts/` and `sslkeys/`, each certificate with the CA bundle cPanel keeps beside it, `<name>.cabundle`, as the rest of its chain, cron jobs from `cron/` and FTP accounts from `proftpdpasswd`. Domain forwarders in `vad/` and domain filters in `vf/` are read for the plan to list.
- Each site's `.htaccess` files, within four directories of its document root and up to 256 KiB each, and the password files their lines name within the account's home, such as those Directory Privacy keeps in `/home/<account>/.htpasswds`. Each password file is checked to be one, lines of `user:hash`, `user:realm:hash` for digest authentication or `group: members` for a group file, before it goes in the account's `.htpasswds` directory here. The plan lists the others for you to copy and set by hand: files outside the home, files named by a path only the old server's Apache resolves, and those beyond a site's first 20.

## Switching

Racksail doesn't change the old server's zones. **Prepare the switch** lists the domains whose TTLs to lower where their DNS is hosted, and **Switch to this server** lists the records to change there, the names mail goes to among them.
