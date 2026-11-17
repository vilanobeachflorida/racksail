---
title: "From Plesk"
description: "Import Plesk subscriptions with their sites, mail, databases and DNS."
---

Racksail reads a Plesk server live over SSH: every subscription with everything it has, from Plesk's own database, through the `plesk` command, and from the files Plesk keeps. Nothing changes on the Plesk server while it is read. See [Moving to Racksail](../overview/) for the steps every migration goes through.

## Connect as root

Choose **Plesk** when you start the migration, and sign in as `root`, with its password or a key in root's `authorized_keys`. Root runs `plesk db`, which signs in to Plesk's database as Plesk's own administrator, so no database password is asked for. A server where `plesk version` doesn't run, or doesn't name a Plesk release, is refused before anything else is read.

Plesk Obsidian and Onyx on Linux are read, with Debian's, Ubuntu's and Red Hat's layouts. Windows servers aren't.

## What comes over

| On Plesk | Here |
|---|---|
| Subscriptions | Accounts, one for each subscription with hosting, named after its system user when that is a valid account name, which you can change in the plan, each with a user for its owner who gets the panel's emails at its customer's email |
| Service plans | Plans, with their limits on sites, mailboxes, databases and disk space; a plan's sites are its domains and its subdomains together |
| Domains, additional domains and subdomains | Sites, with their document roots and the domain aliases that serve the same site |
| PHP handlers | Each site's PHP version, from the handler Plesk runs it with, as `plesk bin php_handler --list` says |
| `.htaccess` files | The native stack, or the Apache-compatible stack when they need Apache |
| MySQL and MariaDB databases and their users | Databases, and users with their hosts, grants and passwords |
| Mail accounts, forwarders, aliases and catch-all addresses | Mail domains, mailboxes with their mail, forwarders and aliases |
| Automatic replies | Automatic replies, with their subjects, text and end dates |
| DNS zones | Zones with their records while the [DNS](../../modules/dns/) module is on, the records that pointed at the Plesk server pointing here; the SOA and the apex's name servers are this server's own |
| Scheduled tasks | Scheduled jobs of the sites whose files they run, from each subscription's system user's crontab |

Passwords keep working. Plesk keeps most of them encrypted with its secret key, `/etc/psa/private/secret_key`, which Racksail reads only when it copies, never while it scans. No password comes over as it was typed: a mailbox's comes over as an Argon2id hash, and a database user's as MySQL's own hash, the one MySQL keeps when it is of that kind, or one made from the password otherwise. A password Racksail can't read or use is listed in the plan, and its owner sets a new one.

The scan reads certificates, the subscriptions' system users and FTP users too, and the plan lists them, but they stay behind: no module here imports them yet, and the plan says so. A certificate is listed with its names and expiry; Plesk keeps it in one file with its key, so nothing of it is copied. Racksail issues certificates for the sites itself once their domains point here. System and FTP users are read as SFTP users with the password hashes the server keeps for them, since Racksail doesn't serve FTP.

## What the plan tells you

- **Sites that need Apache.** WordPress's rules, Laravel's, a redirect to HTTPS, caching and compression are what the native stack does anyway. A rewrite of its own, a password-protected directory, `<Files>` rules or headers put the site on the Apache-compatible stack, and the plan shows the line that did it.
- **Databases that stay behind.** PostgreSQL databases, and databases on a database server other than the Plesk server, are listed: copy those yourself.
- **Forwarding domains.** A domain that only forwards visitors elsewhere is listed; publish a redirect for it here.
- **Mail of domain aliases.** An alias that receives its domain's mail is listed; add it as a mail domain here.
- **Zones.** Zones Plesk is a secondary server for, switched-off zones, records outside a zone and record types the archive doesn't carry are listed and left out.
- **Scheduled tasks.** Tasks that name paths under the subscription's directory, `/var/www/vhosts/<domain>`, run in the account's own directory here, so check their commands. Variables such as `MAILTO` don't come over.

A site whose document root is inside another's is copied as a site of its own and left out of the other's copy. A site whose document root isn't within its subscription's directory, once every link on the way is followed, comes over without its files, and the plan says so.

## Where the data comes from

- Site files from each document root, such as `/var/www/vhosts/<domain>/httpdocs`, with rsync. They are read as the subscription's own system user, never as root, so a link the subscription makes leads nowhere it couldn't read anyway. A file only root reads stays behind, and the **Copies** tab says how many did.
- Databases with `plesk db dump`, streamed from the Plesk server.
- Mail from `/var/qmail/mailnames/<domain>/<mailbox>/Maildir`, as Maildir, with rsync.

Plesk keeps its zones in its own database, so the switch doesn't change them on the Plesk server: preparing lists the domains whose TTLs to lower where their DNS is hosted, and the switch lists the records to change there. While the domains' name servers are still Plesk's, lower the TTLs in Plesk's DNS settings before you switch.
