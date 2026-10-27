---
title: "From Plesk"
description: "Import Plesk subscriptions with their sites, mail, databases and DNS."
---

Racksail's own Plesk source, which reads subscriptions live over SSH, isn't part of this release. A Plesk server is a Linux server you reach over SSH, so its subscriptions come over today with the [Any server over SSH](../ssh/) source, one subscription per migration. See [Moving to Racksail](../overview/) for the steps.

## Where Plesk keeps things

Sign in as `root` and map, for each subscription:

- **Sites**: each domain's files are in `/var/www/vhosts/<domain>/httpdocs`, and the scan offers the directories under `/var/www`. Give each the domain it serves, with `httpdocs` as its document root when you map the domain's whole directory.
- **Databases**: Plesk's MariaDB or MySQL reads with the `admin` user; sign-in as root reads them when `/root/.my.cnf` holds that user's password. Their users come over with their grants and password hashes.
- **Mail**: map each mailbox with its password, and give the server's IMAP, usually the server's own name on port 993.

Lower the TTLs where the domains' DNS is hosted, Plesk's own zones included, before you switch: the switch lists the records to change there.
