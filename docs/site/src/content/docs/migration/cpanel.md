---
title: "From cPanel"
description: "Import cPanel accounts with their sites, mail, databases and DNS."
---

Racksail imports cPanel accounts from the archives cPanel makes of them: the `cpmove-<account>.tar.gz` files that WHM's transfers and `pkgacct` write, and the full backups an account makes from cPanel's **Backup** page, named `backup-<date>_<account>.tar.gz`. It can read an archive you upload or one it downloads, or have a whole server's accounts backed up and copied through WHM. Nothing in the accounts changes on the old server. See [Moving to Racksail](../overview/) for the steps every migration goes through.

## Three ways to connect

Choose **cPanel** when you start the migration, then how Racksail reaches the archives:

- **Upload** an archive from your computer. One archive may hold several accounts' `cpmove-<account>` directories; each comes over as an account.
- **Download** an archive from an HTTPS address, such as a backup kept on another server.
- **WHM** reads a whole server. Give WHM's address, such as `https://cpanel.example.net:2087`, and an API token of root's from WHM's **Manage API Tokens**, and, for copying the backups, the server's SSH host key fingerprint, its SSH port, and root's password or a key in root's `authorized_keys`. Racksail lists the accounts and packages through WHM's API, has cPanel make each account's full backup in the account's home, waits until cPanel has finished it, and copies it over SSH. Each scan and each copy of the data has cPanel make the backups anew, so the last copy before the switch brings what the accounts have then.

Racksail only reads the old server over SSH, so the backups stay in the accounts' homes there, one for each scan and copy, as `backup-<date>_<account>.tar.gz`. They count toward each account's disk quota: delete them once the migration is finished.

An archive without an account's `cp/<account>` file is refused before anything else is read.

## What comes over

| On cPanel | Here |
|---|---|
| Accounts | Accounts, under the same name, with the contact email |
| Packages | Plans, with their limits on sites, mailboxes, databases and disk space |
| Main domains, addon domains, subdomains and parked domains | Sites, with their document roots from the account's userdata; parked domains and `www.` names are the main domain's aliases, and an addon domain keeps the subdomain cPanel made for it as an alias |
| MultiPHP versions | Each site's PHP version, such as 8.1 for `ea-php81` |
| MySQL databases and users | Databases from the archive's dumps, and users with their hosts, grants and password hashes from `mysql.sql` |
| Mail domains and mailboxes | The same, with the mailboxes' mail, quotas and password hashes |
| Forwarders and default addresses | Aliases, and a domain's catch-all when its default address forwards to an address |
| Autoresponders | Automatic replies, with their subjects, text and dates |
| DNS zones | Zones with their records while the [DNS](../../modules/dns/) module is on, the records that pointed at the old server pointing here; the SOA and the apex's name servers are this server's own |
| SSL certificates and keys | Certificates with their keys and chains, each matched with its key by its public key |
| Cron jobs | Scheduled jobs, from the account's crontab |
| FTP accounts | SFTP users with the same password hashes and home directories |

Passwords keep working: mailboxes, database users and FTP accounts come over with the hashes cPanel keeps, written as `{SHA512-CRYPT}` and the like. A hash Racksail can't use, such as a locked password, is listed in the plan, and its owner sets a new password.

## What the plan tells you

- **PHP versions.** A site that inherits the server's default PHP version runs this server's default; choose its version in the site's settings.
- **Database grants.** A grant on a pattern of databases, such as `acme\_%`, or on a single table doesn't come over; grant it again here. PostgreSQL databases stay behind: dump them with `pg_dump` and import them by hand.
- **Mail.** Forwarders to programs and files, such as `|/home/acme/bin/handler.php`, don't come over, nor do automatic replies of addresses that aren't mailboxes.
- **Certificates.** Certificates without their keys, and expired ones, stay behind; the edge obtains new certificates once the domains point here.
- **Cron jobs.** Jobs that name paths under `/home/<account>` run in the account's own directory here, so check their commands. `@reboot` lines and variables such as `MAILTO` don't come over.
- **FTP accounts.** Racksail doesn't serve FTP, so FTP accounts come over as SFTP users where a module here takes them. An FTP account kept to a directory outside its account's home stays behind.
- **Suspended accounts** come over active; suspend them here if they should stay so.
- **Records outside a zone**, and record types the archive doesn't carry, such as `HINFO`, are listed and left out.

A site whose document root is inside another's, such as a subdomain in `public_html/shop`, is copied as a site of its own and left out of the other's copy. When a document root is a `public`, `web`, `htdocs` or `webroot` directory, its parent comes over with it, as a Laravel app's does.

A site whose document root isn't within its account's home comes over without its files, and the plan says so: copy them by hand.

## Where the data comes from

Everything comes from the account's archive:

- Site files and mail from the account's home directory, which `pkgacct` packs in `homedir.tar` within the archive and cPanel's own backups keep under `homedir/`. Mail is in `mail/<domain>/<mailbox>`, as Maildir, and the mailboxes' passwords and quotas in `etc/<domain>/`.
- Databases from the dumps in `mysql/`, and their users and grants from `mysql.sql`.
- Zones from `dnszones/`, forwarders from `va/`, certificates and keys from `sslcerts/` and `sslkeys/`, cron jobs from `cron/` and FTP accounts from `proftpdpasswd`.

The scan reads what is in the home, such as the mailboxes' passwords and automatic replies, from a copy of `homedir.tar` in the migration's staging directory, so an archive packed by `pkgacct` needs room there for its home once more, until the migration is finished.

## Switching

Racksail doesn't change the old server's zones. **Prepare the switch** lists the domains whose TTLs to lower where their DNS is hosted, and **Switch to this server** lists the records to change there, the names mail goes to among them.
