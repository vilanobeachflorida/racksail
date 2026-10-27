---
title: "Migration"
description: "Importers for CWP, cPanel, DirectAdmin, HestiaCP and VestaCP, Plesk, Unraid and any SSH server, with migration plans, previews and cutover."
---

The Migration module brings accounts, sites, databases, mail and DNS over from another server: it reads what the old server holds, makes a plan with what won't come over as it is, copies the data, imports the accounts as one change you can undo, shows every site at an address of its own before its domain moves, and switches the domains when you say so. The old server only changes if you let the switch change its zones. Find it under **Migrations** in the panel.

Racksail reads two kinds of servers so far:

- **CentOS Web Panel**, read over SSH as root: see [From CentOS Web Panel](../../migration/cwp/).
- **Any server over SSH**, whose sites, databases and mailboxes you map yourself: see [From any server over SSH](../../migration/ssh/).

Add-ons can add more sources through the `provide.importer` hook point, and they show in the same list.

## Turning it on

Nothing is installed when the module is on. A migration installs what it needs the first time: sshpass when it signs in with a password, rsync with the first copy, and isync's `mbsync` when it first copies mail from an IMAP server. Everything that reaches the old server runs as `racksail-migration`, a system user of its own, so a server that answers something unexpected can't reach beyond the migration's own directory.

## How a migration goes

[Moving to Racksail](../../migration/overview/) walks through it in full. In short:

1. **Start a migration** with the old server's address, the user and its password or private key, and confirm its SSH host key: Racksail shows the fingerprints the server answers with, and every connection afterwards checks the one you chose.
2. **Scan** reads the old server and makes the plan: the accounts with the names they get here, what each has, the modules that keep it, and the warnings. Accounts whose names are taken here, or aren't valid account names, block the copy until you rename or skip them.
3. **Copy the data** brings the files, database dumps and mail into `/srv/racksail/migration/<migration>` on this server. Copying again only brings what changed.
4. **Import the accounts** makes them here with their plans, sites, databases, mailboxes and the rest, as one change with a preview. Once it applies, a job puts the data in place.
5. **Previews** show each imported site at a name under this server's, such as `example-com-1a2b3c4d.server.example.net`, with its links rewritten to stay on the preview.
6. **Prepare the switch** a day before lowers the domains' TTLs, then **Switch to this server** copies what changed once more and points the domains here. **Catch up mail** brings what still arrived on the old server.
7. **Finish** takes the previews down and deletes the copies, or **Roll back** removes everything the migration imported and puts the old server's zones back.

Each step is a change of the migration with a preview, and the job it starts shows its progress under **Jobs**.

## What comes over, and where it goes

What a source holds is described in the items of the [portable account archive](../backups/), so the modules that import archives import migrations too: [Web hosting](../web/) takes sites and their cron jobs, [Databases](../databases/) databases and their users with their grants and password hashes, [Mail](../mail/) mail domains, mailboxes, aliases, forwarders and automatic replies with the mailboxes' password hashes, and [Hosting business](../hosting/) the source's packages as plans. The plan lists the modules each account needs; turn them on before importing. Items that no module here imports yet, such as zones while the [DNS](../dns/) module is off, stay behind, and the plan says so.

Sites whose `.htaccess` files only say what Racksail's native stacks do anyway, such as WordPress's or Laravel's front controller, a redirect to HTTPS, caching and compression, run on the native stack. As soon as one line says something only Apache does, such as a rewrite of its own, a password-protected directory or a header it sets, the site goes on the Apache-compatible stack. The plan shows every line with what becomes of it. `php_value` lines are listed as PHP settings to set in the site's settings.

## Hook points and events

Validate hooks at `migration.cutover.before` can stop a switch, and observe hooks at `migration.cutover.after` hear about it, with the migration's domains. Besides the events of the kind and its actions, the module publishes `migration.migration.scan_completed`, `.copy_completed`, `.import_completed`, `.cutover_completed`, `.catch_up_completed`, `.finish_completed`, `.rollback_completed` and `.job_failed` when a step's job ends.

## Permissions

Migrations are the server's: people need `migration.migration.create` to start one and look up a server's host keys, and `migration.migration.update` to change, copy and import. An import makes accounts and what they have as the person importing, so it also needs the permissions to make those.

## Metrics and health

The module reports `racksail_migration_migrations` by stage, `racksail_migration_staged_bytes` and `racksail_migration_failed_copies`, and the health report's `migrations` check fails while a migration's last job failed.

## Trying it in development

`racksail dev` runs against a simulated server, which reaches two simulated servers to migrate from: a CWP server at `192.0.2.10` and a plain Debian web server at `192.0.2.20`. Their root passwords are in `test/fixtures/migration/cwp/source.json` and `test/fixtures/migration/generic/source.json`.
