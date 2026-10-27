---
title: "Moving to Racksail"
description: "How migrations work: plans, previews, test runs and the cutover."
---

A migration moves what another server keeps, its accounts, sites, databases, mail and DNS, to this one in steps you can check and undo. The old server keeps serving everything until you switch, and the migration only reads it, unless you let the switch change its zones.

Turn on the [Migration](../../modules/migration/) module, then open **Migrations → Start a migration**.

## Before you start

- The old server must be reachable over SSH from this one. A migration signs in with a password or a private key without a passphrase.
- Turn on the modules that keep what comes over: usually [Web hosting](../../modules/web/), [Databases](../../modules/databases/) and [Mail](../../modules/mail/), with [Hosting business](../../modules/hosting/) for plans and [DNS](../../modules/dns/) for zones. The plan says which are needed.
- Make sure this server has room: the data is copied once into the migration's staging directory, `/srv/racksail/migration`, and once where it is imported, until the migration finishes.

## 1. Connect and confirm the host key

Give the server's name or address, its SSH port, the user and the password or key, then **Look up its host key**. Compare the fingerprint with what the old server shows, for example with `ssh-keygen -l -f /etc/ssh/ssh_host_ed25519_key.pub` there, and choose the one that matches. Every connection afterwards refuses a server that answers with another key.

The address is checked before anything connects: a migration never connects to this server itself, a loopback or link-local address, or one of this server's own addresses.

## 2. Scan and read the plan

**Scan the source** reads what the server holds, changing nothing there, and makes the plan:

- every account, with the name it gets here, which you can change, and whether it comes over;
- what to know first: names that are taken or aren't valid account names, which block the copy until you change them; password hashes that can't come over, whose owners set new passwords; sites that need the Apache-compatible stack because of their `.htaccess` files; modules that are off; and what nothing here imports yet;
- the modules that keep what comes over, and how much data comes over.

Change the names and the accounts that come over, then **Save the choices**. Scan again whenever the old server changed.

## 3. Copy the data

**Copy the data** copies each site's files and each mailbox with rsync, and each database with `mysqldump` or `pg_dump` on the old server, into the staging directory, and keeps the password hashes and certificate keys the items need as the migration's own secret. **Copies** lists every piece with its size and when it was copied. Copy again as often as you like: only what changed comes over. To spare the old server, give the migration a bandwidth cap, `bandwidthKiB`, through the API or the `racksail` command.

## 4. Import

**Import the accounts** previews one change with every account, plan, site, database, mailbox and zone it makes. Applying it makes them, then a job puts the data in place: files copied into each site, dumps loaded and mail imported, messages the mailbox has already left out. Accounts that are already imported aren't imported again, so you can import some accounts now and the rest later.

## 5. Check the previews

**Previews** lists an address for every imported site, under this server's own name. It shows the site from this server, as it will be once its domain moves, with the links, redirects and cookies it answers with rewritten to the preview's names, so you stay on this server as you click around. Search engines are told not to list previews.

## 6. Switch

A day or so before, **Prepare the switch** lowers the TTLs of the domains' records to the TTL in the switch settings, 300 seconds when left out, on the old server's zones when the migration may change them. The screen says when resolvers have forgotten the old TTLs.

**Switch to this server** copies what changed once more and puts it in place, then:

- with **Change the zones on the old server too**, points the names that pointed at the old server here, on the old server's own zones, so visitors and mail come here even before the domains' name servers change;
- lists the name servers to delegate the domains to at their registrar, for the zones this server serves, and the records to change by hand where neither server serves a domain.

Mail sent while the records move may still reach the old server. **Catch up mail** copies the mailboxes again and adds what arrived since; run it until nothing new comes.

## 7. Finish or roll back

**Finish** takes the previews down and deletes the copies in the staging directory; everything imported stays. **Roll back** undoes the imports, which removes the accounts and everything they got, and puts back the zones the migration changed on the old server, exactly as they were, with a newer serial.

## Guides

- [From CentOS Web Panel](../cwp/)
- [From any server over SSH](../ssh/)
- [From cPanel](../cpanel/), [From Plesk](../plesk/), [From DirectAdmin](../directadmin/), [From HestiaCP and VestaCP](../hestiacp/) and [From Unraid](../unraid/)
