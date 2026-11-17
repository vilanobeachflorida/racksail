---
title: "Security scanning"
description: "Malware and web-shell scanning, and system file integrity."
---

The security scanning module looks for what an attacker leaves behind. Scans read accounts' files for PHP web shells with Racksail's own rules and, once you allow it, for malware with [ClamAV](https://www.clamav.net/). Deploys of sites that hold a known web shell are refused before they go live, and releases found to hold one once live are rolled back. Integrity monitoring watches the server's system files, such as those in `/etc` and `/usr/bin`, and tells you when they change. Open **Security scanning** in the rail: the overview counts what needs a look, lists the latest runs and shows what scans look with.

Scans read files through **Files and terminal**, so turn that module on first; without it scans wait and say so.

## Scans

A scan reads files and reports what it finds. Add one on **Security scanning → Scans**; its form asks:

- **What it reads.** A scan of the server reads every account's files, or only the accounts you pick. An account's own scan, which an account's owner can add, reads that account's files. **Paths** narrow it to folders such as `sites`.
- **What it looks for.** **Web shells** runs Racksail's rules for PHP. **Malware** adds ClamAV. **Quarantine** moves what the scan finds into quarantine at once; otherwise it is only reported.
- **When.** Hourly, daily or weekly at the hour you choose (UTC), or only when you start it. **Scan uploads** also scans files as they are uploaded through the file manager, and sites' new releases as they are deployed.

**Scan now** on a scan starts it as a job, whose log names each file it finds something in. The run's outcome, the files it read and what it found show on the overview, and the scan's status counts its open findings. While **Files and terminal** is off, a scan's status says it is waiting for it, the attention inbox says so too, and a scan started anyway records a failed run that says why.

Deleting a scan deletes its runs and its findings; files it quarantined stay in quarantine until their time is up. Deleting an account deletes what scans found in its files, its scans' runs and its quarantined files.

### Web-shell rules

The rules read PHP files, and any small file that holds PHP, as a shell hidden in an image does. Each rule has a severity:

- **Critical**: a known shell, such as WSO, FilesMan, c99, r57, b374k or a Weevely back door.
- **High**: code that runs what a request sends, such as `eval($_POST[…])` or `system($_GET[…])`, or saves an uploaded file wherever the request says.
- **Medium**: code hidden the way shells hide, such as `eval` of nested `base64_decode` and `gzinflate`.

The overview lists every rule under **What scans look with**. Files larger than the module's **largest file** setting (100 MB by default) are counted as skipped.

### ClamAV

ClamAV is opt-in, since its scanner loads its signatures into about 1 GB of memory. To use it, allow ClamAV in the module's settings, then turn on **Malware** in a scan. Racksail installs ClamAV from Debian the first time a scan needs it, writes its configuration from the module's settings and keeps its signature updater, `clamav-freshclam`, running. The scanner, `clamav-daemon`, starts when a scan needs it and stops ten minutes after the last one. It follows no symbolic link, so a link in one account's files can't make it read another's.

The signatures are checked for several times a day (**signature checks a day**, 12 by default). **Check for new signatures** on the overview asks right away, and the attention inbox says when the signatures are more than three days old. Once no scan looks for malware, ClamAV's services stop; its packages are removed with the module.

## Findings

Each file a scan found something in is a finding, on **Security scanning → Findings** and in the [attention inbox](../home/) of those who may see the account's files. A finding is about one file: found again, it stays one finding with the time it was last seen. The list opens on the open findings, with a tab for each other state and one for all, and shows a page at a time, newest first; **Show more** loads the next.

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

Quarantined files are deleted for good after **quarantine days** (90 by default). They stay out of backups on purpose, so a restore never brings malware back. Removing the module without its data deletes them; removing it with its data keeps them.

## Deploys

While **block deploys** is on, as it is by default, deploys, pushes and refreshes of [sites](../web/) are checked before anything goes live. The check reads what the change would make live: an uploaded archive, or the files of the site it copies from, as pushing staging to production and refreshing staging from production do, read through that site's current release the way the copy reads them. A file a critical or high rule matches stops the change, and the change says which file and which rule; a preview of the change shows the refusal too, without recording it. Remove the file and deploy again. If you know the file is safe, mark its finding **It's safe**: a deploy that holds the same contents then goes ahead.

A release built from Git, or downloaded from an archive's URL, only exists once it is checked out or downloaded, so it is read as soon as it is live. If it holds a known web shell, the module rolls the site back to the ready release before it, as a change of its own that names the file and what it matched, and the finding and the `security.deploy.refused` event say it was rolled back. A site edited in place has no release to go back to, so what is found in it is reported, not rolled back.

When the check before a change can't finish in time, as when the agent is away, the change goes ahead and the check once it is live reads its files. With **block deploys** off, nothing is refused or rolled back. Either way, each scan that scans uploads and reads the account's files scans a site's new release as soon as it is live.

## File integrity

Integrity monitoring records a baseline of system files: a digest of each file's contents, its permissions, owner and, for a link, its target. It then checks the files against it on a schedule and lists what changed, appeared or went on **Security scanning → File integrity**, and in the attention inbox. Set it up at **Security scanning → File integrity → Watched folders and actions**; by default it watches `/etc`, `/usr/bin`, `/usr/sbin`, `/usr/local/bin`, `/usr/local/sbin`, the systemd units in `/usr/lib/systemd/system`, `/boot` and `/root/.ssh`, leaving out logs and files that change on their own, such as `resolv.conf`.

The first baseline is recorded within a minute of setting integrity monitoring up. **Check now** checks right away. After a change you expect, such as a package upgrade, **Accept changes** records the files as they are as the new baseline, with a note of why. Changing the watched folders records a new baseline on the next check. The digests are HMAC-SHA-256, keyed with a key that only the agent reads and that stays out of the panel's database, so a digest of a secret file, such as `/etc/shadow`, can't be used to test guesses of what it holds; files that not everyone may read are recorded without their size. Nothing of what the files hold leaves the agent, and integrity monitoring can only watch system folders, never accounts' files. When the key changes, as after the module is removed and set up again, the next check records a new baseline.

## Settings

The module's settings are:

| Setting | Default | What it does |
| --- | --- | --- |
| Largest file | 100 MB | Files larger than this are counted as skipped. |
| Signature checks a day | 12 | How often ClamAV checks for new signatures. |
| Quarantine days | 90 | How long quarantined files are kept. |
| Block deploys | On | Whether deploys, pushes and refreshes holding a known web shell are refused, and releases found to hold one once live rolled back. |

## Permissions

| Permission | Lets someone |
| --- | --- |
| `security.scan.*` | See, add, change and delete scans, and start them. |
| `security.finding.read` | See findings and scans' runs in the files they may see. |
| `security.finding.manage` | Quarantine, ignore or resolve findings. |
| `security.quarantine.read` | See quarantined files. |
| `security.quarantine.manage` | Put quarantined files back or delete them. |
| `security.integrity.read` | See which system files changed. |
| `security.signatures.update` | Have ClamAV check for new signatures now. |

Scan, finding and quarantine permissions can be granted on one account; those of integrity monitoring and ClamAV only on the server.

## Events, hooks and metrics

The module publishes `security.finding.created`, `security.file.quarantined`, `security.file.released`, `security.file.purged`, `security.integrity.changed` and `security.deploy.refused`, which webhooks and automations can follow. Observe hooks at `security.run.after` get each run with what it found, to tell someone or open a ticket.

Monitoring records `racksail_security_findings_open` by severity, `racksail_security_quarantined_files`, `racksail_security_runs_total` by outcome, `racksail_security_found_total`, `racksail_security_deploys_refused_total` and `racksail_security_integrity_changes`, and watches ClamAV's signature updater while a scan looks for malware. The health report checks that the updater runs and that the last integrity check finished.

## API

Besides the operations of scans and integrity monitoring, the API has `GET /api/v1/security/findings`, `POST /api/v1/security/findings/{id}/state`, `POST /api/v1/security/findings/{id}/quarantine`, `GET /api/v1/security/quarantine`, `POST /api/v1/security/quarantine/{id}/restore`, `DELETE /api/v1/security/quarantine/{id}`, `GET /api/v1/security/runs`, `GET /api/v1/security/integrity/report`, `GET /api/v1/security/engines` and `POST /api/v1/security/clamav/signatures`. Each that changes something takes `dryRun` and an `Idempotency-Key`, and is recorded in the audit log. A dry run changes nothing: a quarantine's checks with the agent that the file is still there to move, and a restore's that nothing is in the way.

The lists answer a page at a time, newest first, with only what the caller may see. `limit` sets how many rows a page holds (100 by default, at most 500), and the answer's `next`, empty on the last page, is the `cursor` that gets the next one.
