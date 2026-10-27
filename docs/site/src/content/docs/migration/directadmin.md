---
title: "From DirectAdmin"
description: "Import DirectAdmin users with their sites, mail, databases and DNS."
---

Racksail's own DirectAdmin source, which reads DirectAdmin's backup archives, isn't part of this release. A DirectAdmin server is a Linux server you reach over SSH, so its users come over today with the [Any server over SSH](../ssh/) source, one user per migration. See [Moving to Racksail](../overview/) for the steps.

## Where DirectAdmin keeps things

Sign in as `root` and map, for each user:

- **Sites**: each domain's files are in `/home/<user>/domains/<domain>/public_html`. Map the domain's directory with `public_html` as its document root, or `public_html` itself.
- **Databases**: named `<user>_<name>` in MariaDB or MySQL, which root reads with the password DirectAdmin keeps in `/usr/local/directadmin/conf/mysql.conf` once it is in `/root/.my.cnf`. Their users come over with their grants and password hashes.
- **Mail**: map each mailbox with its password, and give the server's IMAP, usually `mail.<domain>` on port 993.

Lower the TTLs where the domains' DNS is hosted before you switch: the switch lists the records to change there.
