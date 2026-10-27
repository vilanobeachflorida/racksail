---
title: "From cPanel"
description: "Import cPanel accounts with their sites, mail, databases and DNS."
---

Racksail's own cPanel source, which reads cpmove archives and live servers through a WHM API token, isn't part of this release. A cPanel server is a Linux server you reach over SSH, though, so its accounts come over today with the [Any server over SSH](../ssh/) source, one account per migration. See [Moving to Racksail](../overview/) for the steps.

## Where cPanel keeps things

Sign in as `root` and map, for each account:

- **Sites**: the main domain's files are in `/home/<user>/public_html`; addon domains and subdomains are in the directories WHM lists for them, usually `/home/<user>/<domain>` or `/home/<user>/public_html/<sub>`. The scan offers each `public_html`, and you add the others' domains on the mapping screen.
- **Databases**: named `<user>_<name>` in MariaDB or MySQL. Their users come over with their grants and password hashes.
- **Mail**: map each mailbox with its password, and give the server's IMAP, usually `mail.<domain>` on port 993.

Lower the TTLs where the domains' DNS is hosted, cPanel's own zones included, before you switch: the switch lists the records to change there.
