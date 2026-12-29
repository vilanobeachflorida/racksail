---
title: "Security scanning"
description: "Malware and web-shell scanning, and system file integrity."
---

The security scanning module looks for what an attacker leaves behind. Scans read accounts' files for PHP web shells with Racksail's own rules and, once you allow it, for malware with [ClamAV](https://www.clamav.net/). A site's new files that hold a known web shell are kept from going live, whether they come from a deploy, a push, a rollback or a catalog app's install or upgrade. Integrity monitoring watches the server's system files, such as those in `/etc` and `/usr/bin`, and tells you when they change. Open **Security scanning** in the sidebar: the overview counts what needs a look, lists the latest runs and shows what scans look with.

Scans read files through **Files and terminal**, so turn that module on first; without it scans wait and say so.

## Scans

A scan reads files and reports what it finds. **Security scanning → Scans** lists the scans with what each looks for, when it runs, how it last went and its open findings. Add one with **Add a scan**, or change one with **Edit**; the form asks:

- **What it reads.** A scan of the server reads every account's files, or only the accounts you pick. An account's own scan, which an account's owner can add, reads that account's files. **Paths** narrow it to folders such as `sites`.
- **What it looks for.** **Web shells** runs Racksail's rules for PHP. **Malware** adds ClamAV. **Quarantine** moves what the scan finds into quarantine at once; otherwise it is only reported.
- **When.** Hourly, daily or weekly at the hour you choose (UTC), or only when you start it. **Also scan new files and releases** scans files as they arrive in an account's files through the file manager, uploaded, saved, extracted, compressed, copied, moved, renamed or brought back from the trash, and sites' new releases as they are deployed. An archive extracted, or files copied or moved, into a folder that holds the paths a scan reads has those paths scanned.

**Scan now** on a scan starts it as a job, after a preview of the change, and the job's log names each file it finds something in. The run's outcome, the files it read and what it found show on the overview, and the scan's status counts its open findings. While **Files and terminal** is off, a scan's status says it is waiting for it, the attention inbox says so too, and a scan started anyway records a failed run that says why.

Deleting a scan deletes its runs and its findings; files it quarantined stay in quarantine until their time is up. Deleting an account deletes what scans found in its files, its scans' runs and its quarantined files.

### Web-shell rules

The rules read PHP files, and any small file that holds PHP, as a shell hidden in an image does. Each rule has a severity:

- **Critical**: a known shell, such as WSO, FilesMan, c99, r57, b374k or a Weevely back door.
- **High**: code that runs what a request sends, such as `eval($_POST[…])` or `system($_GET[…])`, or saves an uploaded file wherever the request says.
- **Medium**: code hidden the way shells hide, such as `eval` of nested `base64_decode` and `gzinflate`.

The overview lists every rule under **What scans look with**. Files larger than the module's **Largest file scans look into, in MB** setting (100 MB by default) are counted as skipped.

### ClamAV

ClamAV is opt-in, since its scanner loads its signatures into about 1 GB of memory. To use it, open **Settings → Security scanning**, choose **Allow ClamAV** and apply the change, then turn on **Malware** in a scan. Allowing it installs nothing yet; **Stop allowing ClamAV** makes malware scans fail until it is allowed again. Racksail installs ClamAV from Debian the first time a scan needs it, writes its configuration from the module's settings and keeps its signature updater, `clamav-freshclam`, running. The scanner, `clamav-daemon`, starts when a scan needs it and stops ten minutes after the last one. It follows no symbolic link, so a link in one account's files can't make it read another's. The server's agent renders ClamAV's configuration itself from the settings, and nothing else may write in `/etc/clamav`, so even a panel that was broken into can't have ClamAV run a command or run as another user.

The signatures are checked for several times a day (**Signature updates a day**, 12 by default). Changing the module's settings rewrites ClamAV's configuration as soon as the change is applied: the signature updater restarts to read it, and so does the scanner when it runs and no scan is using it; otherwise the scanner reads it the next time it starts. **Check for new signatures** on the overview asks right away, and the attention inbox says when the signatures are more than three days old. Once no scan looks for malware, ClamAV's services stop; its packages are removed with the module.

## Findings

Each file a scan found something in is a finding, on **Security scanning → Findings** and in the [attention inbox](../home/) of those who may see the account's files. The inbox lists the newest 200 open findings one by one, and counts the rest in one item for each account that has more, or for the whole server for those who see all of it. A finding is about one file: found again, it stays one finding with the time it was last seen. The list opens on the open findings, with a tab for each other state and one for all, and shows a page at a time, newest first; **Show more** loads the next.

- **Quarantine** moves the file out of the account's files. A file that changed since it was found is left alone.
- **It's safe** marks the finding as ignored: scans and deploy checks leave files with exactly these contents in the account alone, until the contents change.
- **Resolved** marks it as dealt with. A whole run that no longer finds a file resolves its finding by itself, and a scan that finds the file again opens it again.
- **Open again** undoes **It's safe** or **Resolved**.

Each of these asks first, with a preview of what it changes that the server works out without changing anything: a quarantine's preview checks the file is still there to move and says when the quarantined copy would be deleted for good. Nothing is sent until a preview has worked; when one doesn't, the dialog says why and offers **Preview again**. Confirming sends the change once, even when you have to try again after a dropped connection.

A file found inside an archive uploaded for a deploy shows as the file within the archive, such as `theme/shell.php in sites/blog/uploads/theme.zip`. It can't be quarantined on its own; delete the archive instead.

## Quarantine

Quarantined files live in the agent's own state, `/var/lib/racksail-agent/security/quarantine`, which only root reads, so nothing the account runs, nothing the panel serves and not even the panel's own user can reach them. **Security scanning → Quarantine** lists them with where each was and why.

- **Put back** writes the file where it was, or at another path within the account's files that you give, owned by the account's user. It never replaces a file that is there now, and marks the finding as safe. Its preview says when a file is in the way, and previews again as you change the path.
- **Delete for good** deletes it at once.

Quarantined files are deleted for good after **Days quarantined files are kept** (90 by default). They stay out of backups on purpose, so a restore never brings malware back. Removing the module without its data deletes them; removing it with its data keeps them.

## Deploys

While **Keep site files holding a web shell from going live** is on, as it is by default, every way a [site](../web/)'s files go live is checked:

- **Deploys, pushes and refreshes** are checked before anything goes live. The check reads what the change would make live: an uploaded archive, or the files of the site it copies from, as pushing staging to production and refreshing staging from production do, read through that site's current release the way the copy reads them.
- **Every release web hosting builds** is read in full on the server it is built on, once its files are in place and its build and the commands set to run before it goes live have run, and before it is marked complete, so a release that holds a known web shell never goes live. That covers releases fetched from Git, unpacked from an upload, copied from another site, and downloaded from an app's address, as installing a [catalog](../marketplace/) app and upgrading it to a new release do without a deploy, and the releases a branch's [preview](../web/#webhooks-and-previews) builds.
- **Rollbacks**, and changes of a site's settings that make a release kept on the server live again, such as undoing a rollback, are checked before the release goes live: a release already found to hold a web shell is refused at once. A kept release the module hasn't read lately, as after the panel restarted, is read again once it is live.
- **Files an app fills into a site edited in place**, which has no release to read before they are live, are read as soon as they are, and so are **releases web hosting makes live by itself**, outside any change, as when a site waited for its runtime to be built first, about a minute after they go live.

A file a critical or high rule matches stops the change, and the change says which file and which rule. A preview of the change shows the refusal too, without recording it, for what it can read before the change runs: an upload, or the files a copy reads, but not what a release's build fetches. Remove the file and deploy again. If you know the file is safe, mark its finding **It's safe**: a deploy that holds the same contents then goes ahead.

A release refused while it is built is left unfinished, so it can't be made live, and the next deploy builds a new one. As soon as the change fails, each file the check refused gets a finding, and the `security.deploy.refused` event names the release, so you can mark a finding **It's safe** and deploy again right away. A plan tried again with the same release, as a site's reconcile is, says so once.

A release found to hold a known web shell once live, such as a kept release read again or one web hosting made live outside any change, is rolled back to the ready release before it, passing over any release with a finding of its own, as a change of the module's that names the file and what it matched; the finding and the `security.deploy.refused` event say it was rolled back. A site edited in place has nothing to go back to: its files stay live, the shell included, until someone deals with the finding, and the finding and the event say so.

The check is a security policy, so it fails closed for the code a site runs, and it has 9 seconds to read the files. The rules first look over each file in one pass for the words a shell can't do without, and only read closer the few files that hold them, so a check reads several hundred megabytes of PHP a second; how fast the disk hands the files over usually matters more. Files named as PHP are read first, every one of them: a release with more than one check reads before it goes live, 200,000 files named as PHP or 1 GiB of them, is refused and says so, and so is one whose PHP files take longer than the 9 seconds to read. The other files, such as images, are read for a shell hidden in them with the time left, and a file among them that holds PHP counts as PHP. What the 9 seconds don't reach of them doesn't hold the deploy up: the read of the release before it is marked complete reads the rest, and refuses the release when it finds a shell, so a site with gigabytes of media deploys with the defaults. A site edited in place has no release to read first, so what a push into it leaves unread is read once live, and a shell found then is reported. A framework's shared folders, such as WordPress's uploads, are linked into a release rather than part of it, and links aren't followed, so most sites' media isn't read before they go live anyway. A zip upload's PHP files are read on their own, but a tar.gz upload is read through to its end to find them, its images and other media included, as a compressed tar can't pass over what it holds: a large one takes longer than a folder of the same files, and one that takes longer than the 9 seconds is refused and says so, so upload a site with much media as a zip archive. When the agent is away the change is refused and says why; try again in a moment. A change whose files the check can't read at all, such as an archive in a format it doesn't read, is refused too, and says why, rather than going live unread. When reading the PHP files takes longer than the 9 seconds, the change is refused and says that too: the server reads files it has just read faster, so trying again may fit, and otherwise leave out code the site doesn't need, or turn **Keep site files holding a web shell from going live** off while it deploys. The read of a release before it is marked complete has no time limit of its own: it is a step of the deploy, as the build is, and takes as long as the release needs. A release it can't read is refused and says so; try again in a moment. A check once live is read in parts however large the files are, and one that can't finish fails its job, which the attention inbox shows. With **Keep site files holding a web shell from going live** off, nothing is refused or rolled back. Either way, each scan that scans new files and reads the account's files scans a site's new release as soon as it is live.

## On a cluster

With the [Multi-server](../cluster/) module, an account's files are on the server the account runs on, and the module reaches them there: scans read them with the web-shell rules, the checks of what a deploy puts live read a site's new files on the server the site runs on, where what a release's check refused waits until the module takes it, and a file found there is quarantined there, where its quarantined copy is kept. The module takes what a check refused as soon as the deploy fails, and what checks left on any server before it started, as when the panel restarted, as soon as that server is online and answers. **Put back** writes it there again while the account still runs there; once the account runs on another server, the copy can only be deleted. ClamAV runs on the panel's own server alone, so the files of an account on another server are read with the rules alone, the scan's job log says so, and what ClamAV found in them before stays open. File integrity watches the panel's own server's system folders.

## File integrity

Integrity monitoring records a baseline of system files: a digest of each file's contents, its permissions, owner and, for a link, its target. It then checks the files against it on a schedule and lists what changed, appeared or went on **Security scanning → File integrity**, and in the attention inbox. Set it up at **Security scanning → File integrity → Watched folders and actions**; by default it watches `/etc`, `/usr/bin`, `/usr/sbin`, `/usr/local/bin`, `/usr/local/sbin`, the systemd units in `/usr/lib/systemd/system`, `/boot` and `/root/.ssh`, leaving out logs and files that change on their own, such as `resolv.conf`.

The first baseline is recorded within a minute of setting integrity monitoring up. **Check now** on **Security scanning → File integrity** checks right away. After a change you expect, such as a package upgrade, **Accept changes** records the files as they are as the new baseline. Both preview the change first.

Nothing changes the baseline without someone accepting it. Files you stop watching, as when you exclude a folder, keep their place in the baseline, so once they are watched again they are compared with what they were, and a file that appeared there meanwhile is reported as new; leaving `/usr/bin` out for a while can't hide a change made meanwhile, even if changes are accepted in between. Only files the baseline never covered, such as those of a folder you add, join it on their own. The digests are HMAC-SHA-256, keyed with a key that only the agent reads and that stays out of the panel's database, so a digest of a secret file, such as `/etc/shadow`, can't be used to test guesses of what it holds; files that not everyone may read are recorded without their size. Nothing of what the files hold leaves the agent, and integrity monitoring can only watch system folders, never accounts' files. When the key changes, as after the agent's state is lost or restored, contents can't be compared with the baseline any more. The checks then compare permissions, owners and which files are there, the screen and the attention inbox say the key changed, and nothing else changes until someone accepts a new baseline.

## Settings

The module's settings are on **Settings → Security scanning**, which also allows ClamAV. Changing them previews the change first, like any other:

| Setting | Default | What it does |
| --- | --- | --- |
| Largest file scans look into, in MB | 100 | Files larger than this are counted as skipped. |
| Signature updates a day | 12 | How often ClamAV checks for new signatures; the signature updater restarts to follow a change. |
| Days quarantined files are kept | 90 | How long quarantined files are kept. |
| Keep site files holding a web shell from going live | On | Whether a site's new files holding a known web shell are kept from going live: a change is refused, and a release web hosting builds is read before it is marked complete. |

### What the module keeps

Scans' runs are kept for 90 days, and at most the newest 500 of each scan. Resolved findings are kept for 90 days after they were resolved, and at most the newest 10,000. Open, quarantined and ignored findings stay as long as their file does, since scans and deploy checks act on them. The module deletes what is past this once an hour.

## Permissions

| Permission | Lets someone |
| --- | --- |
| `security.scan.*` | See, add, change and delete scans, and start them. |
| `security.finding.read` | See findings and scans' runs in the files they may see. |
| `security.finding.manage` | Quarantine, ignore or resolve findings. |
| `security.quarantine.read` | See quarantined files. |
| `security.quarantine.manage` | Put quarantined files back or delete them. |
| `security.integrity.read` | See which system files changed, and what integrity monitoring watches. |
| `security.integrity.create`, `security.integrity.update`, `security.integrity.delete` | Turn integrity monitoring on, change which folders it watches and how often, or turn it off. |
| `security.integrity.check` | Check the system files against the baseline now. |
| `security.integrity.accept` | Accept the changes found into a new baseline. |
| `security.signatures.update` | Have ClamAV check for new signatures now. |
| `core.module.update` | Allow ClamAV and change the module's settings. |

Scan, finding and quarantine permissions can be granted on one account; those of integrity monitoring and ClamAV only on the server. The module's screens show only the sections someone may open, and someone who reads one account's findings sees the rules scans use, but not ClamAV's state, which is the server's.

## Events, hooks and metrics

The module publishes `security.finding.created`, `security.file.quarantined`, `security.file.released`, `security.file.purged`, `security.integrity.changed`, `security.deploy.refused` and `security.run.finished`, which webhooks and automations can follow, and which keep the module's screens current as scans run and find. Files uploaded or put in place in a burst faster than the module takes them are read back from the event timeline, so each is scanned. Observe hooks at `security.run.after` get each run with what it found, to tell someone or open a ticket.

Monitoring records `racksail_security_findings_open` by severity, `racksail_security_quarantined_files`, `racksail_security_runs_total` by outcome, `racksail_security_found_total`, `racksail_security_deploys_refused_total` and `racksail_security_integrity_changes`, and watches ClamAV's signature updater while a scan looks for malware. The health report checks that the updater runs and that the last integrity check finished.

## API

Besides the operations of scans and integrity monitoring, the API has `GET /api/v1/security/summary`, `GET /api/v1/security/findings`, `POST /api/v1/security/findings/{id}/state`, `POST /api/v1/security/findings/{id}/quarantine`, `GET /api/v1/security/quarantine`, `POST /api/v1/security/quarantine/{id}/restore`, `DELETE /api/v1/security/quarantine/{id}`, `GET /api/v1/security/runs`, `GET /api/v1/security/integrity/report`, `GET /api/v1/security/engines` and `POST /api/v1/security/clamav/signatures`. Each that changes something takes `dryRun` and an `Idempotency-Key`, and is recorded in the audit log. A dry run changes nothing: a quarantine's checks with the agent that the file is still there to move, and a restore's that nothing is in the way.

`GET /api/v1/security/summary` counts the open findings the caller may see, whole and by severity, and the files in quarantine when the caller may see those; the home card and the overview show it. The lists answer a page at a time, newest first, with only what the caller may see. `limit` sets how many rows a page holds (100 by default, 50 for scans' runs, at most 500), and the answer's `next`, empty on the last page, is the `cursor` that gets the next one. `GET /api/v1/security/findings` takes `account`, and with it `folder`, such as `sites/blog`, for the findings below a folder of the account's files, or `site`, a site's ID, for the findings of that site's files wherever web hosting keeps them; an account's **Security** tab lists its findings by `account`, and a site's by `site`.
