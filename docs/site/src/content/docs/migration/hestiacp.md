---
title: "From HestiaCP and VestaCP"
description: "Import HestiaCP and VestaCP users with their sites, mail, databases and DNS."
---

Racksail's own HestiaCP and VestaCP source, which reads their backup archives, isn't part of this release. Both run on Linux servers you reach over SSH, so their users come over today with the [Any server over SSH](../ssh/) source, one user per migration. See [Moving to Racksail](../overview/) for the steps.

## Where HestiaCP and VestaCP keep things

Sign in as `root` and map, for each user:

- **Sites**: each domain's files are in `/home/<user>/web/<domain>/public_html`. Map the domain's directory with `public_html` as its document root, or `public_html` itself.
- **Databases**: named `<user>_<name>` in MariaDB or MySQL, or PostgreSQL when the user's databases are there. Their users come over with their grants and password hashes.
- **Mail**: map each mailbox with its password, and give the server's IMAP, usually `mail.<domain>` on port 993.

Lower the TTLs where the domains' DNS is hosted, HestiaCP's own zones included, before you switch: the switch lists the records to change there.
