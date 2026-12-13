---
title: "From Plesk"
description: "Import Plesk subscriptions with their sites, mail, databases and DNS."
---

Racksail reads a Plesk server live over SSH: every subscription with everything it has, from Plesk's own database, through the `plesk` command, from PostgreSQL's catalog when Plesk keeps PostgreSQL databases, and from the files Plesk keeps. Nothing changes on the Plesk server while it is read. See [Moving to Racksail](../overview/) for the steps every migration goes through.

## Connect as root

Choose **Plesk** when you start the migration, and sign in as `root`, with its password or a key in root's `authorized_keys`. Root runs `plesk db`, which signs in to Plesk's database as Plesk's own administrator, so no database password is asked for. A server where `plesk version` doesn't run, or doesn't name a Plesk release, is refused before anything else is read.

Plesk Obsidian and Onyx on Linux are read, with Debian's, Ubuntu's and Red Hat's layouts, and so are older releases' database users, each of one database, from before a user could use every database of a subscription. Windows servers aren't.

PostgreSQL is read as its `postgres` system user, through `runuser`, which signs in over PostgreSQL's local socket without a password. When PostgreSQL asks `postgres` for a password there, which `pg_hba.conf` decides, the plan says its databases can't be read and they stay behind: let `postgres` sign in by its system user (`local all postgres peer`) while the migration runs, or copy them yourself.

## What comes over

| On Plesk | Here |
|---|---|
| Subscriptions | Accounts, one for each subscription, named after its system user when that is a valid account name, which you can change in the plan. A subscription without hosting, such as one for mail alone, has no system user: its account is named after its customer's login, or after its domain when the customer is Plesk's administrator or another account has that name. Each account has a user for its owner, called by the customer's name, who gets the panel's emails at the customer's email |
| Service plans | Plans, with their limits on sites, mailboxes, databases and disk space; a plan's sites are its domains and its subdomains together |
| Domains, additional domains and subdomains | Sites, with their document roots and the domain aliases that serve the same site |
| PHP handlers | Each site's PHP version, from the handler Plesk runs it with, as `plesk bin php_handler --list` says |
| `.htaccess` files | The native stack, or the Apache-compatible stack when they need Apache |
| MySQL, MariaDB and PostgreSQL databases on the Plesk server, and their users | Databases, and users with their hosts, grants and passwords. A user of one database gets that one; a user Plesk lets use every database of its subscription gets each of them that comes over |
| Mail accounts, forwarders, aliases and catch-all addresses | Mail domains, mailboxes with their mail, forwarders and aliases. A domain's catch-all is read from where Plesk keeps it, with the domain's own settings or with its mail service's, and the mail service's says what it does where both do |
| Automatic replies | Automatic replies, with their subjects, text and end dates, or without an end date from a Plesk that keeps none |
| DNS zones | Zones with their records while the [DNS](../../modules/dns/) module is on, the records that pointed at the Plesk server pointing here; the SOA and the apex's name servers are this server's own |
| Scheduled tasks | Scheduled jobs of the sites whose files they run, from each subscription's system user's crontab |
| SSL/TLS certificates | [Uploaded certificates](../../modules/web/#uploaded-certificates) of the accounts, with their keys and the authorities' certificates Plesk keeps with them, each serving its site's names until it expires |
| System users and FTP users | SFTP users while the [Files](../../modules/files/) module is on, with the passwords the Plesk server keeps for them, since Racksail doesn't serve FTP: the system user reaches all of the account's files, and an FTP user the folder it was kept to |

A certificate still valid is listed with its names and expiry, and one that expired stays behind. Plesk keeps a certificate in one file with its key, so no file of it is copied: the copy reads the certificate, its chain and its key from Plesk's database, and keeps them with the migration's secrets until the import. The edge gets certificates of its own for the sites' names once one that came over expires or is deleted.

Passwords keep working. Plesk keeps most of them encrypted with its secret key, `/etc/psa/private/secret_key`, which Racksail reads only when it copies, never while it scans. No password comes over as it was typed:

- A mailbox's comes over as an Argon2id hash, or as the crypt hash Plesk keeps.
- A MySQL user's comes over as MySQL's own hash, the one MySQL keeps when it is of that kind, or one made from the password otherwise.
- A PostgreSQL user's comes over as the SCRAM-SHA-256 verifier PostgreSQL keeps, or one made from the password Plesk keeps, which works whatever the user is called here. Otherwise it comes over as an MD5 hash, which PostgreSQL salts with the user's name: the one PostgreSQL keeps, when Plesk doesn't keep the password in a form Racksail reads, or one made from a password of characters beyond ASCII, which PostgreSQL normalizes before it hashes one. An MD5 hash works only while the user keeps its name, so the plan lists each user whose password comes over as one: give it a new password if the import names it otherwise, as it does on a database server accounts share, where users' names start with the account's. A password Plesk keeps encrypted is read only when it is copied, so one beyond ASCII among those is in the panel's log instead.
- A system or FTP user's comes over as the crypt hash in `/etc/shadow`.

A password Racksail can't read or use is listed in the plan, and its owner sets a new one: a database user's that neither Plesk nor its database server keeps in a form Racksail reads, a mailbox's hash of a kind Racksail doesn't know, and a system or FTP user's that is locked, or missing. The scan finds the locked system and FTP users from the start of their lines in `/etc/shadow`, never reading a hash. When copying can't read a password the plan expected, such as when the secret key is missing or a password doesn't decrypt with it, the panel's log says which item it was, and its owner sets a new one.

## What the plan tells you

- **Sites that need Apache.** WordPress's rules, Laravel's, a redirect to HTTPS, caching and compression are what the native stack does anyway. A rewrite of its own, a password-protected directory, `<Files>` rules or headers put the site on the Apache-compatible stack, and the plan shows the line that did it. Sites that share a document root each go by its `.htaccess` files.
- **Databases that stay behind.** Databases on a database server other than the Plesk server, Microsoft SQL Server's, and PostgreSQL's when PostgreSQL can't be read as `postgres`, are listed: copy those yourself. Their users stay behind with them, and are listed too. Databases and users come over by name, so a PostgreSQL database or user with the name of a MySQL one is listed and stays behind too. So is a user of none of the subscriptions Plesk lists, such as one of every database of a subscription read from a Plesk whose database users don't say whose. When PostgreSQL says its version but not its databases' sizes, or which hashes it keeps of its users' passwords, the plan says so: the room the copy is checked to have leaves those databases out, and what the plan says of those users' passwords goes by what Plesk keeps alone.
- **Mailboxes that forward.** An address here is a mailbox or a forwarder, so a Plesk mailbox that also forwards its mail comes over as a mailbox, and the plan lists where it forwarded to: set its forwarding again in the mailbox's settings here. An automatic reply here is a mailbox's, so one of a mail account that only forwards, which comes over as a forwarder, is listed instead: set it up on a mailbox here if the address should still answer.
- **Catch-alls.** A catch-all that forwards to an address that can't be read is listed with its mail domain: set it again in the mail domain's settings here.
- **Forwarding domains.** A domain that only forwards visitors elsewhere is listed; publish a redirect for it here.
- **Mail of domain aliases.** An alias that receives its domain's mail is listed; add it as a mail domain here.
- **Zones.** Zones Plesk is a secondary server for, switched-off zones, records outside a zone and record types the archive doesn't carry are listed and left out.
- **Scheduled tasks.** A task comes over with the site whose files it runs: the first path its command names that is a site's directory, or within one, such as a script below the document root, or the directory a Laravel task changes to, above its `public` document root. One that runs no site's files is listed and stays behind. Only the sites' own directories are copied of a subscription's directory, `/var/www/vhosts/<domain>`, so the plan names each path a task runs there that isn't copied, such as a script in `bin` or a backup in `private`: copy what it needs yourself. Tasks that name paths there run where the account's files are here, so check their commands. Variables such as `MAILTO` don't come over.
- **FTP users.** Each FTP user is listed with the folder it is kept to. The sites' files are in folders of their own here, so check that the folder still holds what the user should reach.

## Where the data comes from

- Site files from each document root, such as `/var/www/vhosts/<domain>/httpdocs`, with rsync. When the document root is a `public`, `web`, `htdocs`, `www`, `html` or `webroot` directory, its parent comes over with it, as Laravel's does. They are read as the subscription's own system user, never as root, so a link the subscription makes leads nowhere it couldn't read anyway. A file only root reads stays behind, and the **Copies** tab says how many did.
- Nothing else of a subscription's directory is copied: files beside the document roots, such as `/var/www/vhosts/<domain>/private`, `bin` or `logs`, stay on the Plesk server. Copy what you need of them yourself.
- MySQL and MariaDB databases with `plesk db dump`, in one transaction rather than with the tables locked, with their routines, triggers and events, streamed from the Plesk server. Those are mysqldump's options, which `plesk db dump` passes on, written after the database's name as Plesk's command-line reference writes them.
- PostgreSQL databases with `pg_dump` as `postgres`, without their owners and grants, which come over as the database users'.
- Mail from `/var/qmail/mailnames/<domain>/<mailbox>/Maildir`, as Maildir, with rsync.

A site whose document root is inside another's is copied as a site of its own and left out of the other's copy. A site whose document root isn't within its subscription's directory, once every link on the way is followed, comes over without its files, and the plan says so.

Plesk's database is read a page at a time where an answer could be large, such as every zone's records, and an answer that still fills what a read keeps, 32 MiB, is never taken without its last rows: the scan fails when that is the subscriptions or their domains, and otherwise the plan lists what couldn't be read, which stays behind.

Plesk keeps its zones in its own database, so the switch doesn't change them on the Plesk server: preparing lists the domains whose TTLs to lower where their DNS is hosted, and the switch lists the records to change there. While the domains' name servers are still Plesk's, lower the TTLs in Plesk's DNS settings before you switch.
