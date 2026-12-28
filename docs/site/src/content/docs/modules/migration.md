---
title: "Migration"
description: "Importers for CWP, cPanel, DirectAdmin, HestiaCP and VestaCP, Plesk, Unraid and any SSH server, with migration plans, previews and cutover."
---

The Migration module brings accounts, sites, databases, mail and DNS over from another server: it reads what the old server holds, makes a plan with what won't come over as it is, copies the data, imports the accounts as one change you can undo, shows every site at an address of its own before its domain moves, and switches the domains when you say so. The old server only changes if you let the switch change its zones. Find it under **Migrations** in the panel.

Racksail reads these servers so far:

- **CentOS Web Panel**, read over SSH as root: see [From CentOS Web Panel](../../migration/cwp/).
- **cPanel**, from the archives it makes of accounts, uploaded or fetched over HTTPS, or a whole server's accounts live through WHM's API and SSH: see [From cPanel](../../migration/cpanel/).
- **DirectAdmin**, from the backup it makes of a user or a reseller, uploaded or fetched over HTTPS: see [From DirectAdmin](../../migration/directadmin/).
- **HestiaCP and VestaCP**, from the backup the panel makes of a user, uploaded or fetched over HTTPS: see [From HestiaCP and VestaCP](../../migration/hestiacp/).
- **Plesk**, read over SSH as root: see [From Plesk](../../migration/plesk/).
- **Unraid**, its shares, containers and virtual machines, read over SSH while it runs or from its flash drive once its disks move into this server: see [From Unraid](../../migration/unraid/).
- **Any server over SSH**, whose sites, databases and mailboxes you map yourself: see [From any server over SSH](../../migration/ssh/).

Add-ons can add more sources through the `provide.importer` hook point, and they show in the same list; [Importers](../../addons/importers/) says how to write one.

Each source says how it is reached: over SSH, from a backup archive uploaded to the migration, from an archive fetched over HTTPS, through the old panel's HTTPS API, or from a directory mounted on this server, such as the old server's disk. The new migration screen asks for what the chosen way needs, with the source's own settings beside it. A mounted directory is read by Racksail's agent, as root, without following a link anywhere from `/mnt` or `/media` down, so a link the old server's owner left on its disk can't lead the migration to this server's own files: mount the disk at a directory, not at a link to one.

## Turning it on

Nothing is installed when the module is on. A migration installs what it needs the first time: sshpass when it signs in with a password, rsync with the first copy, isync's `mbsync` with OpenSSL when it first copies mail from an IMAP server, whose certificate it reads before connecting, and curl when it fetches an archive or files over HTTPS, with OpenSSL to read the key of a server whose certificate it pins. Everything that connects to the old server runs as `racksail-migration`, a system user of its own: SSH, rsync, mbsync and curl, so a server that answers something unexpected can't reach beyond the migration's own directory. Taking data out of an uploaded or fetched archive, tar with gzip or zstd and zip, is done by Racksail's agent, which runs as root: every file it writes belongs to `racksail-migration` and goes through a view of the migration's directory that follows no link, which keeps what an archive holds inside it, and it decodes an archive with bounded memory, so a crafted one can't exhaust the server. The client of an old panel's HTTPS API runs in the panel's own process and only reads the API's answers, up to a size it caps; like every connection a migration makes, it refuses this server's own addresses, loopback, link-local and multicast ones.

## How a migration goes

[Moving to Racksail](../../migration/overview/) walks through it in full. In short:

1. **Start a migration** with the old server's address, the user and its password or private key, and confirm its SSH host key: Racksail shows the fingerprints the server answers with, and every connection afterwards checks the one you chose.
2. **Scan** reads the old server and makes the plan: the accounts with the names they get here, what each has, the modules that keep it, and the warnings. Accounts whose names are taken here, or aren't valid account names, block the copy until you rename or skip them.
3. **Copy the data** brings the files, database dumps and mail into `/srv/racksail/migration/<migration>` on this server. Copying again only brings what changed. Before it copies anything, the migration checks that the disk has room for it while keeping what the server keeps free for itself, a twentieth of the disk and at least 1 GiB.
4. **Import the accounts** makes them here with their plans, sites, databases, mailboxes and the rest, as one change with a preview. Once it applies, a job puts the data in place, and only then do the sites and apps start, each with the data it had. However the change is applied, from the migration or later from the **Changes** screen, the migration records the import and puts the data in place. If that fails, what was made waits until you try it again; finish the migration to start it without the rest of the data.
5. **Previews** show each imported site at a name under this server's, such as `example-com-1a2b3c4d.server.example.net`, with its links rewritten to stay on the preview.
6. **Prepare the switch** a day before. When the migration may change the old server's zones, it lowers their records' TTLs there; otherwise it lists the domains whose TTLs to lower where their DNS is hosted. Then **Switch to this server** copies what changed once more and points the domains here: the old server's zones when it may change them, and otherwise a list of the records to change where each domain's DNS is hosted, which includes the names the domains' mail goes to. **Catch up mail** brings what still arrived on the old server.
7. **Finish** takes the previews down and deletes the copies, or **Roll back** removes everything the migration imported and puts the old server's zones back.

Each step is a change of the migration with a preview, and the job it starts shows its progress under **Jobs**.

The plan's screen chooses what comes over: tick the accounts, give them other names, untick single items that stay behind, give domains other names here, and choose the reseller the accounts go to and plans here for them to go on instead of copies of the old server's packages. An account whose owner's email the source has comes with a user for its owner, under the account's name, who has no password yet: open that user, choose **Help them back in** to make a [sign-in link](../../security/sign-in/#getting-back-in) they choose a password with, and pass it on.

The **Copies** tab has a **bandwidth cap**, in KiB a second, for each copy of files and each database dump, so the old server keeps serving while it is read. Mail copied over IMAP isn't capped, since `mbsync` has no such setting.

Sites' files are read on the old server as the user they belong to rather than as root: a panel account's own user, or on any other server the owner of the site's directory, unless you choose another on the mapping screen. A link someone makes on the old server while the migration runs then leads nowhere that user couldn't read already. The **Copies** tab says who each copy was read as, and how many files that user couldn't read, which stayed behind. Copies of an Unraid server's apps' data keep the owners their files have on the old server, by number, and the tab says how many did and names the owners this server keeps for itself, whose files are the migration user's. A share's files are put in root's name and the shares' group, as every share's are, whoever had them there.

## What comes over, and where it goes

What a source holds is described in the items of the [portable account archive](../backups/), so the modules that import archives import migrations too: [Web hosting](../web/) takes sites, their cron jobs and certificates, [Databases](../databases/) databases and their users with their grants and password hashes, [Mail](../mail/) mail domains, mailboxes, aliases, forwarders and automatic replies with the mailboxes' password hashes, [DNS](../dns/) zones, [Files](../files/) SFTP users with their password hashes, which is what FTP users become, since Racksail doesn't serve FTP, and [Hosting business](../hosting/) the source's packages as plans. The plan lists the modules each account needs; turn them on before importing. Items that no module here imports, such as zones while the DNS module is off, stay behind, and the plan says so. So do items a module here can't take as they are, each with why, such as a cron job of no site that comes over.

Scheduled jobs here run their commands without a shell, and what they print goes to the account's log. So a cron job's command loses the redirections it ends with that throw its output away or send its errors along, such as `>/dev/null 2>&1`, and comes over without them. A command that still needs a shell, with a pipe, `&&`, `;` or a redirection to a file, stays behind, and the plan says so: put what it runs in a script and schedule that. With the Hosting business module on, a package that comes over as a plan includes scheduled jobs when the accounts on it bring cron jobs that come over, as the old server let them run them. A plan here that the accounts go on instead and that doesn't include scheduled jobs, or keeps what its accounts run in containers or in a system container or VM, leaves their cron jobs behind, and the plan says so; the accounts come over without them.

With the [Multi-server](../cluster/) module, the accounts a migration brings start on the panel's own server, where it puts their data, whatever the placement settings say; [move them](../cluster/#moving-an-account) to another server of the cluster once they are here.

Zones come over with the records that pointed at the old server, at the address the migration reaches it at or at a zone apex's, pointing at this server's addresses instead, so the domains point here as soon as they are delegated to this server's name servers. SPF policies that named the old server's addresses name this server's, so the mail sent from here passes. When a domain's mail comes over too, its zone leaves the domain's mail records to [Mail](../mail/), which keeps its own: the old server's MX records go, and so do its SPF, DMARC, MTA-STS and TLS reporting policies for the domain, since a second policy of a kind beside Mail's would void both. Records of other servers stay as they were. When the plan gives a domain another name, the names records lead to under it, such as a CNAME's, an MX's or an SPF `include:`, are renamed with it.

Sites whose `.htaccess` files only say what Racksail's native stacks do anyway, such as WordPress's or Laravel's front controller, a redirect to HTTPS, caching and compression, run on the native stack. As soon as one line says something only Apache does, such as a rewrite of its own, a password-protected directory or a header it sets, the site goes on the Apache-compatible stack, which runs PHP: a site of static files comes over as a PHP site for that. Node.js, Python and Ruby sites don't read `.htaccess` files here, and the plan says what they leave out. The plan shows every line with what becomes of it. `php_value` lines are listed as PHP settings to set in the site's settings.

The password files that protected directories name come over too, into the account's `.htpasswds` directory, and their `.htaccess` lines are pointed there; that takes the [Files](../files/) module. Only those within where the source keeps the account's files come over, such as its home, through no link that leads elsewhere, read there as the account's own user when the migration signs in as root, and each copy is checked to be a password file before it is put in place. A password file outside, named by a path relative to the old server's Apache, or beyond a site's first 20 is listed for you to copy by hand.

Reading a source only runs what reads: database queries that select or show, with no function that does more, such as one that ends another session, changes a setting, moves a sequence or reaches another server. A database's dump goes straight into its file in the migration's staging directory, which takes its place once the dump is whole.

## Hook points and events

Validate hooks at `migration.cutover.before` can stop a switch, and observe hooks at `migration.cutover.after` hear about it, with the migration's domains. Besides the events of the kind and its actions, the module publishes `migration.migration.scan_completed`, `.copy_completed`, `.import_completed`, `.cutover_completed`, `.catch_up_completed`, `.finish_completed`, `.rollback_completed` and `.job_failed` when a step's job ends.

## Permissions

Migrations are the server's: people need `migration.migration.create` to start one and look up a server's host keys, and `migration.migration.update` to change its settings, mapping and plan, to upload its archive and to import. Each step has a permission of its own: `migration.migration.scan`, `.sync`, `.prepare_cutover`, `.cutover`, `.catch_up`, `.finish` and `.rollback`, and the screens offer each step only to those who may take it. An import makes accounts and what they have as the person importing, so it also needs the permissions to make those.

## Metrics and health

The module reports `racksail_migration_migrations` by stage, `racksail_migration_staged_bytes` and `racksail_migration_failed_copies`, and the health report's `migrations` check fails while a migration's last job failed.

## Trying it in development

`racksail dev` runs against a simulated server, which reaches four simulated servers to migrate from: a CWP server at `192.0.2.10`, whose root signs in with `demo-cwp-password`; a plain Debian web server at `192.0.2.20`, whose root signs in with `demo-ssh-password` and whose IMAP server has `sam@example.org` with `demo-mail-password`; a Plesk server at `192.0.2.30`, whose root signs in with `demo-plesk-password`, with a subscription that has a WordPress site, MySQL and PostgreSQL databases, a mailbox, a zone and an FTP user; and an Unraid server at `192.0.2.40`, read over SSH, whose root signs in with `demo-unraid-password`, with shares on its array and a cache pool, two share users, an app, a plugin, and three VMs: a Debian one and Home Assistant, with a USB stick passed through, bridged to its network, and Windows 11, with a TPM, a graphics card passed through and an installer mounted, behind libvirt's NAT. None of them exists outside development.
