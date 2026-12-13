---
title: "From DirectAdmin"
description: "Import DirectAdmin users with their sites, mail, databases and DNS."
---

Racksail reads the backup DirectAdmin makes of a user or a reseller: the account with everything it has, its package as a plan. Nothing on the DirectAdmin server is read or changed; the backup is all Racksail needs. See [Moving to Racksail](../overview/) for the steps every migration goes through.

## Make a backup

In DirectAdmin, an administrator backs a user up under **Admin Backup/Transfer**, a reseller under **Manage User Backups**, and a user under **Create/Restore Backups**. Each user's backup is one archive, such as `user.admin.acme.tar.gz`, or `.tar.zst` when DirectAdmin compresses with zstd; both are read. A reseller's own backup, `reseller.admin.<name>.tar.gz`, is read the same way.

Choose **DirectAdmin** when you start the migration, then either upload the archive or give the HTTPS address the migration fetches it from, with a token when the address needs one. One migration reads one backup: move each user in a migration of its own. An archive without DirectAdmin's `backup/user.conf` is refused before anything else is read. A backup packed into a directory of another archive is read where it is. An archive that holds several backups is read for the one closest to its top, and the plan names the others, to move each in a migration of its own.

A backup doesn't say which PHP versions the server's slots ran. Give them in **PHP versions**, in the order of `php1_release`, `php2_release` and on in DirectAdmin's `/usr/local/directadmin/custombuild/options.conf`, such as `8.3, 8.1`, so each site runs the version of the slot it chose. Left out, sites run this server's default PHP, and the plan says so.

## What comes over

| In the backup | Here |
|---|---|
| The user | An account, under the same name when it is a valid account name, which you can change in the plan, and, when `user.conf` gives an email, a user of that name with it who owns the account |
| Its package | A plan named after the package, with the limits `user.conf` gives it on disk space, bandwidth, domains, sites (domains and subdomains), databases, mailboxes and forwarders, and shell access when SSH was on. A user without a package, or on limits of its own, which DirectAdmin calls `custom`, gets a plan of its own |
| Domains | Sites, their files from `domains/<domain>` with `public_html` the document root, answering on `www.` too |
| Pointers | Other names the site answers on, each with its `www.`: aliases as they were, and pointers that redirected, which the plan lists to redirect again in the site's settings |
| Subdomains | Sites of their own, their files from `public_html/<subdomain>`, left out of the domain's copy, up to 252 of a domain's |
| PHP versions | Each site's slot's version, from `php1_select` in its `domain.conf`; a domain with PHP off, or without PHP files, is a static site |
| `.htaccess` files | The native stack, or the Apache-compatible stack when they need Apache |
| Databases and their users | Databases from their dumps, plain or compressed, and users with their hosts, grants and password hashes |
| Mailboxes | Mailboxes with their mail, quotas and password hashes, and the account's own mailbox from the archive of its home in the backup, empty when that archive has no `Maildir` |
| Forwarders and catch-alls | Aliases, and the domain's catch-all to the first address it sent mail to |
| Autoresponders and vacation messages | Automatic replies, with their subjects and text, and a vacation message's dates |
| SSL certificates | [Uploaded certificates](../../modules/web/#uploaded-certificates) of the account, with their keys and the chains the backup keeps, each serving its site's names until it expires |
| DNS zones | Zones of each domain and pointer, while the [DNS](../../modules/dns/) module is on, the records that pointed at the old server pointing here |
| Cron jobs | Scheduled jobs, each of the site whose files it names: by the site's directory, its domain's, or the home's `public_html`, which DirectAdmin links to the main domain's, from `/home/<user>`, `~` or `$HOME`, or from the home itself, where cron runs a job. A job that names no site's files is of the site whose address it fetches, as one that runs WordPress's cron with `wget` or `curl` is |
| FTP accounts | SFTP users with their password hashes, while the [Files](../../modules/files/) module is on, since Racksail doesn't serve FTP. They sign in after the account's name, such as `acme-designer` for `designer@example.com`. Each is kept to the folder that holds the files it was kept to, such as a site's `sites/<name>/files/public_html`, `sites` when it was kept to `domains`, or the account's whole folder when it was kept to the whole home |

Passwords keep working: mailboxes, database users and FTP accounts come over with the hashes the backup keeps, written as `{SHA512-CRYPT}`, `{MD5-CRYPT}` and the like. A hash Racksail can't use, such as MySQL 8's `caching_sha2_password`, is listed in the plan, and its owner sets a new password. The account's own mailbox signs in with the account's password on DirectAdmin, which the backup doesn't keep, so its owner sets a new one.

The backup doesn't say which engine its databases ran on. They are read as MariaDB's, which DirectAdmin installs, unless their collations are MySQL 8's own, such as `utf8mb4_0900_ai_ci`.

The scan reads SSL certificates and checks that the backup has their keys, without reading those, and the plan lists them; the copy reads the keys, and they come over together. The edge gets certificates of its own for the sites' names once one that came over expires or is deleted.

## Resellers

A reseller's backup holds the reseller's own account and the packages it sold, not the accounts it sold them to: those are backups of their own, each read in a migration of its own. The reseller comes over as an account on its reseller package, and the plan lists what it could sell, from `reseller.conf`, to set on the reseller here.

The plan lists the packages it sold, named in `packages.list` with their settings in `packages/<name>.pkg`, with their limits, up to 200 of them. They don't come over with the reseller: a migration brings a plan with the accounts on it, so a package's plan comes over with its accounts' own backups. Migrate each under the reseller here, and the first account on a package brings its plan there, which the others go on. A package whose settings aren't in the backup is listed as such.

A user a reseller created says so in the plan: choose the reseller here the migration puts the account and its plan under, in the migration's choices.

## What the plan tells you

- **Limits plans don't have.** Inodes, FTP accounts, mailing lists, autoresponders and pointers are counted on DirectAdmin and not here; the plan lists those the package limited. Anonymous FTP doesn't come over.
- **Sites that need Apache.** Each site's `.htaccess` files are read: WordPress's rules, Laravel's, a redirect to HTTPS, caching and compression are what the native stack does anyway, so those sites run natively. A rewrite of its own, a password-protected directory, `<Files>` rules or headers put the site on the Apache-compatible stack, and the plan shows the line that did it. `php_value` lines are PHP settings to set in the site's settings. The password files of protected directories come over among the site's files, in its `.htpasswd` directory, and the plan lists them to set by hand.
- **Mail.** A forwarder to a program or a file, such as `|/usr/local/bin/handler.php`, and one that refused or dropped mail, are listed and left out. A catch-all that sent mail to a program, a file or more than one address sends it to its first address alone here, and one that dropped mail refuses it here. Mail to a pointer went to its domain's addresses on DirectAdmin; here a pointer gets no mail of its own, so the plan lists the pointers: make each a mail domain whose addresses forward to the domain's to keep its mail.
- **Databases.** A character set no engine names gives way to the engine's default, and a host the users connected from that isn't an address, a name or a pattern is left out of where they connect from.
- **Cron jobs.** Jobs that name paths under `/home/<user>` find the account's files laid out differently here, so check their commands. A job comes over with the site it runs, so one that names neither the files nor an address of a site that comes over, such as a script of the account's own in its home, is listed and doesn't come over: set it up again by hand. `@reboot` lines and variables such as `MAILTO` don't come over.
- **Certificates.** A certificate that expired, or whose key isn't in the backup, is read and listed with a warning, and isn't offered to come over.
- **Large backups.** The scan lists an archive's first 100,000 entries. Past them, the sizes of what comes over are estimates and `.htaccess` files aren't read, and the plan says so. It reads up to 32 MiB of a backup's settings and of the files it reads for them, the settings the copies need first, then the certificates, zones, automatic replies, packages and sites' `wp-config.php` and `.htaccess` files; the plan lists those it didn't read, whose settings don't come over.
- **Crowded domains.** A site answers on 100 names at most, its own among them, so a domain with more pointers comes over answering on its `www.` and the first pointers, and the plan lists the others to add to another site. A domain's copy leaves out the directories of 252 subdomains at most, so further subdomains come over among the domain's files in `public_html` rather than as sites of their own, and the plan lists them.
- **FTP accounts.** Each one signs in as an SFTP user, after the account's name, rather than with its FTP login, and the plan says what each signs in as. Each one's folder is named after the site whose files it was kept to, as the site is named here, such as `sites/example/files` for `example.com`; check it once the accounts are imported if the site was named otherwise. One kept to a directory that held sites' directories, such as `domains`, is kept to the folder that holds their folders, `sites`, or to the site's folder when it held one site, and the plan lists where each site's files go; when that folder would hold other sites' files too, it is kept to an empty folder of the directory's name instead. One kept to a site's files that held other sites', such as a domain's `public_html` with its subdomains, doesn't reach those sites' folders, and the plan lists them. One kept to files that don't come over, such as a directory of the home outside its sites, is kept to an empty folder of the same name. One kept to a directory outside the user's home is listed and left out, and one whose password hash Racksail can't use gets no password until one is set.
- **HTTPS from its own files.** A domain that served HTTPS from a `private_html` of its own, rather than the link to `public_html` DirectAdmin makes, serves `public_html` on HTTPS here.
- **Suspended** users and domains come over active, and the plan says which were suspended.

## Where the data comes from

Everything is taken out of the backup where the migration keeps it, in one pass for each archive:

- Site files from `domains/<domain>`, leaving out `logs`, `stats`, `public_ftp` and `private_html`, and the subdomains' directories in `public_html`. Files beside `public_html`, such as an app's code outside the web root, come with them.
- Dumps from `backup/<database>.sql`, decompressed when DirectAdmin compressed them with gzip or zstd.
- Mail from `imap/<domain>/<mailbox>/Maildir`, or from the domain's directory of `backup/` in backups of older versions, and the account's own mailbox from the `Maildir` of `backup/home.tar.gz`, which is taken out of the backup while its mail is copied and removed once it is. A home without a `Maildir` brings that mailbox over empty.
- Settings from `backup/user.conf`, each domain's directory of `backup/`, with the zones of the domain and its pointers and the messages of its mailboxes' automatic replies, each database's `.conf` beside its dump, and a reseller's `backup/reseller.conf`, `backup/packages.list` and the `.pkg` of each package it sold.
