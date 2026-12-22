---
title: "Files and terminal"
description: "The file manager and editor, SFTP users, SSH access, SSH keys and the web terminal."
---

The Files and terminal module works with an account's files in the browser, gives people SFTP access to one folder of them, and opens a shell in the account's sandbox, in the panel's terminal and over SSH. Find it under **Files** in the panel, on an account's screen, which gets **Files**, **SSH keys** and **Terminal log** tabs, and on a site's, whose **Files** tab opens in the site's folder.

Everything the module does to an account's files, it does as the account's own user. What that user may not read, the file manager doesn't open or download, nor anything in a folder that user may not open, and what it may not change, the file manager doesn't change, even for an admin. It deletes and moves only what that user could too: not a folder the user can't empty, whoever owns what is in it, nor what another user owns in a folder with the sticky bit, such as a shared `tmp` folder. Paths stay inside the account's folder: the file manager refuses names with `..` and doesn't follow links, so nothing leads it out of the account's files. It decides what the user may read on the files and folders as it opens them, so one the account renames into place after a check gets it nothing more.

## The file manager

**Files** opens the account's folder: its folders and files, with their size, when they last changed and their permissions. Choose the account at the top when you have more than one. Click a folder to open it, and a part of the path above the list to go back up.

- **Upload** sends files from your computer in pieces of 8 MiB, so large files go through a slow or unsteady connection; a piece that fails is sent again. A file up to 64 GiB can be uploaded, an upload doesn't replace a file of the same name, and the file is put in place only once every piece has arrived whole. The pieces wait outside the account's files until then, so an upload has to fit when it starts: in the disk space the account's quota or its plan leaves its files, the less of the two when both limit them, beside the files its other uploads under way bring, and in what the server has to spare beyond what it keeps free, twice the file's size, as the pieces and the file they make are both there until the pieces go. A quota counts the files as they are then. A plan's limit needs them added up, which takes a while for an account with many files, so that count holds for a minute, along with what was uploaded since; whatever the file manager changes has them added up again for the next upload, and what changes over SFTP or SSH counts within the minute. An account has at most four uploads under way at once, which the API lists, so one left behind can be cancelled. While a cluster is upgraded, a server whose agent is too old to add up an account's files holds uploads to its room and to four at a time, but not to a plan's limit; a quota still refuses a file that doesn't fit as it is put in place. An upload nobody carries on with, as when its page was closed, is let go an hour after its last piece arrived, and one nobody finished a day after it started: it takes no more pieces and holds no room, and its pieces are removed.
- **Download** a file from its menu. **Preview** shows images, video and audio beside the list, and opens a PDF in a new tab.
- **New folder** and **New file** make them where you are.
- **Rename**, **Move** and **Copy** a file or a folder from its menu, or several at once: choose them with their boxes, then use the bar above the list. Moving and copying never replace what is already there.
- **Permissions** take three octal digits, such as `644` for a file anyone may read or `755` for a folder anyone may open. Ticking **Change what the folders hold too** gives every file the digits without execute bits and every folder the digits with an execute bit wherever it can be read, so `644` makes files `644` and folders `755`, the usual permissions of a website. The account's user can only change its own files; one another user owns, such as a file a web server wrote, is left as it is, and the panel says how many were.
- **Compress** makes a zip or tar.gz archive of what you chose, in the same folder. **Extract** unpacks a zip, tar, tar.gz or tar.zst archive into a folder named after it. Devices, pipes and sockets in an archive are left out, and an archive with entries or links that would land outside that folder is refused. Extracting into a folder that isn't empty, which the API's `merge` asks for, writes and replaces only what the account's user could itself, and a hard link in an archive copies only a file the same archive holds. Archives hold up to 500,000 entries and 32 GiB.
- **Find files** looks through the folder and the folders below it, by name, such as `*.php`, or by what files hold, such as `base64_decode`. A search by what files hold reads files up to 4 MiB and shows the first lines of each that match. A search stops after 30 seconds or 200,000 files and folders, and says when it did.
- **Terminal here** opens the account's shell in the folder you are in.

Large folders show their first 10,000 entries; search for the rest, or open the folder in a terminal.

### Editing

Opening a text file opens it in the editor, with the colors of its language. **Save** saves it, or press Ctrl+S (⌘S on a Mac). The editor opens files up to 2 MiB; larger ones and files that don't hold text offer a download instead.

The editor saves only over the version you opened. When someone or something else saved the file after you opened it, such as a deploy, a plugin or another person, the editor says so instead of saving: **Save mine anyway** saves yours over their changes, and **Load theirs** drops yours and shows the file as it is now.

### Comparing with a snapshot

**Compare with a snapshot** shows how a file differs from its copy in a snapshot, the latest one or one you pick: the lines added and removed, stretch by stretch. The snapshots are the Btrfs snapshots Racksail takes of the account's files, such as before risky changes and for [backups](../backups/), so a server whose accounts aren't on Btrfs has none to compare with. Nothing else is read as a snapshot, and in a snapshot too the file manager reads only the account's files, and of them only what the account's user could. A file that isn't there any more shows what the snapshot has of it.

### The trash

Deleting in the file manager moves things to the account's trash, a `.trash` folder of the account's own that the file manager doesn't list. **Trash** shows what it holds, when it was deleted and by whom. **Put back** restores an item where it was, and refuses when something else is there now. **Delete for good** and **Empty the trash** can't be taken back. The trash empties itself of what has been in it longer than the module's settings say, 30 days unless you change it.

Since what is in the trash is deleted for good in the end, only what the account's user could delete goes in it. The trash is a folder of the account's, which SFTP and the shell reach too, so emptying it leaves an item that holds what the user may not delete, such as a folder another user owns, and says so.

What is in the trash counts toward the account's disk space.

## SFTP users

An SFTP user is a sign-in to one folder of an account's files, for a designer, a developer or a backup tool, without the rest of the server and without a shell. Make one under **Files → SFTP users → New SFTP user**:

- **Name**: the user signs in as the account's short name, a dash and this, such as `acme-designer`. Up to 15 lowercase letters, digits, dashes and underscores, starting with a letter or a digit; it can't be changed later, and `shell` is kept for the account's shell.
- **Folder**: the folder the user is kept to, such as `sites/example.com`, made when it isn't there. Leave it empty for all of the account's files.
- **Read only**: the user may download but not change anything.
- **Password** and **SSH public keys**: the user signs in with either, or both. The password is kept only as a hash, so the panel can't show it again. Keys are pasted one per line, as in an `authorized_keys` file; RSA keys need at least 2048 bits, DSA keys and keys with options are refused.
- **Turned off**: the user may not sign in, and keeps its settings for later.

The user connects to the server on its SSH port with any SFTP client, such as FileZilla, WinSCP or `sftp`, and sees its folder alone, under the folder's own name. What it writes belongs to the account's user, as if the account had written it. **Disconnect** ends its open sessions. Changing its password or keys takes effect at once; open sessions go on until they end or are disconnected.

## Shell access and SSH

Shell access gives an account a shell in its sandbox: the shell the panel's terminal opens and, with SSH turned on, the one people reach over SSH. Turn it on under **Files → SSH keys** for the account.

The shell runs as the account's user, in the account's folder, with the account's sandbox: the server's programs can be run but not changed, the account's files are the only ones it can write besides its own temporary folder, it can't gain privileges, so there is no `sudo`, and it can't listen on network ports. What it runs counts toward the account's CPU, memory and process limits.

Mail sent from the shell goes out as the account's, as what its sites send does ([Mail](../mail/#from-sites)). PHP's `mail()` sends with Racksail's `sendmail`, and so does `sendmail` in a command run over SSH, which finds it first on its path. An interactive shell's profile sets the path again, so there run `racksail sendmail`, which takes the same options. Postfix's own `/usr/sbin/sendmail` can't run in the sandbox, and fails at once.

With **Sign in over SSH**, people sign in as the account's short name and `-shell`, such as `ssh acme-shell@server.example.com`, with SSH keys only, never a password:

- **People who sign in with their own keys**: each person you tick signs in with the SSH keys of their own profile, which they keep under **Settings → SSH keys**, while their role lets them sign in to the account's shell. Someone whose role no longer lets them, or who was turned off, is left out, and the screen says so.
- **Further keys**: keys of a deploy tool or of someone without a profile in the panel.

**Keys that sign in** lists every key that reaches the account, of people, of the shell and of SFTP users, whose it is, the name it signs in as and whether it signs in now. SSH sessions get a terminal or run the command they were given, but forward no ports, agents or X11. **Disconnect** ends the SSH sessions open to the account's shell.

SFTP clients and `scp` work with the shell's sign-in too, and run in the same sandbox.

## The terminal

**Files → Terminal** opens the account's shell in the browser. It opens in the account's folder, or in the folder the file manager was in for **Terminal here**. Opening a terminal takes the permission to open terminals of the account, and an account without shell access offers to turn it on.

A terminal nobody types in for 15 minutes closes, even while a program in it keeps showing something, such as `top` or `tail -f`; the settings change how long, for the terminals open then too. Typing in a terminal counts as using the panel, so someone working in it alone isn't signed out for being idle. An open terminal also closes as soon as it couldn't be opened any more: when the sign-in it was opened with ends, as when its person signs out, their session is ended or they are turned off, when the sign-in policy or the person's own allowed addresses no longer let them in from the address it was opened from, when they lose the permission to open it, and when the account's shell access is turned off. It closes when the panel stops too. A check that can't tell, as when the panel is busy for a moment, leaves the terminal open until one can. Each terminal is recorded in the **terminal log**, with who opened it, from which address, when and for how long, and why it closed. Terminals that were open when the panel restarted, such as for an update, show as cut off by the restart.

### The root terminal

Admins whose role lets them open it get **The server** beside the account's shell: the server's own sign-in prompt, where you sign in as `root`, or another user of the server, with its password. You confirm it's you before it opens, as for other sensitive actions in the panel. The panel never signs you in on its own, so the root terminal is no way around the server's passwords.

The terminal log keeps what a root terminal showed, up to 4 MiB of it, and **Play back** shows it again. What was typed but not shown, such as a password, isn't kept. Turn the root terminal off in the module's settings to take it away from everyone; root terminals open then close.

## Suspended accounts

While the [Hosting](../hosting/) module holds an account back, such as when it is suspended, its SFTP users and its shell can't sign in, their open sessions and terminals end, and no terminal of the account opens. Reinstating the account lets them back in, with the settings they had.

## On a cluster

With the [Multi-server](../cluster/) module, an account's files are on the server it runs on, and so is everything here: the file manager and the account's terminal open its files there, its SFTP users and its shell are set up there, and they connect to that server's address. When the account moves to another server, its SFTP users and shell go along, and their sign-ins work at the new server's address once it runs there.

## On a hosting plan

When the hosting module is on, an account's [plan](../hosting/#plans) decides two things here: **Shell access**, without which turning on an account's shell is refused and its people get SFTP alone, and **SSH keys**, without which turning on SSH for the shell and giving an SFTP user keys are refused. What an account had before its plan changed keeps working until someone changes it.

## Settings

The module's settings are part of its `core.module` resource: **Settings → Files and terminal**, or **Edit** on the module's screen under **Panel → Modules**.

| Setting | Default | What it does |
|---|---|---|
| `terminalIdleMinutes` | 15 | How long a terminal nobody types in stays open, from 1 minute to a day |
| `rootTerminal` | on | Whether admins may open the root terminal |
| `sessionLogDays` | 90 | How many days the terminal log, and what root terminals showed, are kept |
| `trashDays` | 30 | How many days what is in an account's trash is kept |

## Who can do what

| Permission | What it lets someone do |
|---|---|
| `files.file.read` | See, download, preview, compare and search an account's files, and see its trash |
| `files.file.write` | Upload, edit, make, rename, move, copy, compress, extract, change permissions of and delete an account's files, and empty its trash |
| `files.shell.terminal` | Open the panel's terminal with an account's shell |
| `files.shell.sign_in` | Sign in to an account's shell over SSH with one's own keys, when its shell access lists the person |
| `files.terminal.root` | Open the root terminal; the server's admins only |
| `files.session.read` | See the terminal log, and play back what root terminals showed |

SFTP users and shell access are resources of the kinds `files.sftp_user` and `files.shell`, with the usual permissions for each operation and action, such as `files.sftp_user.create`. Every change to them is previewed before it is made, and uploads, edits and deletions are recorded in the audit log.

## For administrators

- An account's files are in `/srv/racksail/accounts/<account>`, and its trash in the `.trash` folder there.
- Each SFTP user and each shell with SSH is a user of the server that shares the account's user and group IDs, so what it writes is the account's, and that has no shell of its own and no systemd user manager. Its settings are a `Match User` block in `/etc/ssh/sshd_config.d/racksail-<login>.conf`, and its keys are in `/etc/ssh/racksail-keys/<login>`; Racksail checks the SSH server's settings with `sshd -t` before it reloads it, and leaves the old ones in place when they don't pass.
- An SFTP user is kept to `/run/racksail-sftp/<login>`, where its folder is mounted without devices, set-user-ID programs or executables, and read-only for a read-only user.
- An account's shell is the `racksail-shell-<account>.socket` unit, in the account's slice. The panel's terminals and SSH sessions both join it, so they run with the same sandbox.
- Shells start with `/etc/racksail/generated/shell-<account>/bin` first on their path, which holds a `sendmail` that runs `racksail sendmail`, and with `PHP_INI_SCAN_DIR` naming `/etc/racksail/generated/shell-<account>/php.d` after PHP's own folder, where `sendmail_path` is Racksail's `sendmail`. The sandbox hides `/var/spool`, so Postfix's `sendmail` fails at once rather than wait for ever.
- An SSH sign-in to an account's shell runs `racksail shell join` as the account's user, outside the sandbox, until it reaches the shell. So that the account's programs can't reach into it, it keeps itself from being traced, and before an account's shell takes SSH sign-ins, Racksail raises the kernel's `kernel.yama.ptrace_scope` to 1 when it is lower, now and at boot with `/etc/sysctl.d/05-racksail-ptrace.conf`: a program may then trace only the programs it started. A stricter scope is left as it is. A file in `/etc/sysctl.d` that sorts later and sets it lower wins at boot, until Racksail sets up a shell login again. A server whose kernel has no Yama can't take SSH sign-ins to accounts' shells.
- One system hook point lets add-ons change a login's SSH settings: `system.sshd.config`, with `maxSessions`, `maxAuthTries`, `clientAliveInterval`, `clientAliveCountMax`, `unusedConnectionTimeout` and `logLevel`. Patches can't change a login's name, account or kind, or make a read-only user writable.
- The module publishes `files.terminal.opened`, `files.terminal.closed`, `files.upload.finished`, `files.file.written` when the file manager saves, extracts, compresses, copies, moves or renames files, `files.file.trashed`, `files.file.restored`, `files.trash.emptied`, `files.sessions.ended` and the events of its kinds and their actions, which webhooks and automations can follow, and which [Security scanning](../security/) follows to scan new files.
- Health checks say when the SSH server isn't running or won't take its settings while accounts have logins, and when an SFTP user or a shell failed to be set up. Each account's shell and the SSH server are monitored too.
- Backups include SFTP users and shell access, and an account's portable archive carries them to another Racksail server: SFTP users with their password hashes, and shell access with its further keys and the people listed, those who are users of the new server's panel too. Shell access comes back on a plan that includes it, without SSH sign-in on a plan without SSH keys, and never over shell access the account already has. With SSH sign-in, the archive also lists the shell's login as an SFTP user, which is what other panels make of it. Without SSH sign-in, shell access comes back along with the account's SFTP users; for an account with none, turn it on again under **Files → SSH keys**.
