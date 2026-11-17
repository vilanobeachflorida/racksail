---
title: "Security scanning"
description: "Malware and web-shell scanning, and system file integrity."
---

The security scanning module looks for what an attacker leaves behind. Scans read accounts' files for PHP web shells with Racksail's own rules and, once you allow it, for malware with [ClamAV](https://www.clamav.net/). Deploys of sites that hold a known web shell are refused before they go live. Integrity monitoring watches the server's system files, such as those in `/etc` and `/usr/bin`, and tells you when they change. Open **Security scanning** in the rail: the overview counts what needs a look, lists the latest runs and shows what scans look with.

Scans read files through **Files and terminal**, so turn that module on first; without it scans wait and say so.

## Scans

A scan reads files and reports what it finds. Add one on **Security scanning → Scans**; its form asks:

- **What it reads.** A scan of the server reads every account's files, or only the accounts you pick. An account's own scan, which an account's owner can add, reads that account's files. **Paths** narrow it to folders such as `sites`.
- **What it looks for.** **Web shells** runs Racksail's rules for PHP. **Malware** adds ClamAV. **Quarantine** moves what the scan finds into quarantine at once; otherwise it is only reported.
- **When.** Hourly, daily or weekly at the hour you choose (UTC), or only when you start it. **Scan uploads** also scans files as they are uploaded through the file manager, and sites' new releases as they are deployed.

**Scan now** on a scan starts it as a job, whose log names each file it finds something in. The run's outcome, the files it read and what it found show on the overview, and the scan's status counts its open findings.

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

Each file a scan found something in is a finding, on **Security scanning → Findings** and in the [attention inbox](../home/) of those who may see the account's files. A finding is about one file: found again, it stays one finding with the time it was last seen.

- **Quarantine** moves the file out of the account's files. A file that changed since it was found is left alone.
- **It's safe** marks the finding as ignored: scans leave the file alone until its contents change.
- **Resolved** marks it as dealt with. A whole run that no longer finds a file resolves its finding by itself.

## Quarantine

Quarantined files live in the agent's own state, `/var/lib/racksail-agent/security/quarantine`, which only root reads, so nothing the account runs, nothing the panel serves and not even the panel's own user can reach them. **Security scanning → Quarantine** lists them with where each was and why.

- **Put back** writes the file where it was, owned by the account's user. It never replaces a file that is there now, and marks the finding as safe.
- **Delete for good** deletes it at once.

Quarantined files are deleted for good after **quarantine days** (90 by default). They stay out of backups on purpose, so a restore never brings malware back. Removing the module without its data deletes them; removing it with its data keeps them.

## Deploys

While **block deploys** is on, as it is by default, a deploy of a [site](../web/) is checked before anything goes live: an uploaded archive, or the live files of the site it copies from, as pushing staging does. A file a critical or high rule matches stops the deploy, and the deploy's change says which file and which rule. Remove the file and deploy again.

A deploy from Git can only be read once it is checked out, so its new release is scanned as soon as it is live, by each scan that scans uploads and reads the account's files. When the files can't be read in time, as when the agent is away, the deploy goes ahead and the next scan reads them.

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
| Block deploys | On | Whether deploys holding a known web shell are refused. |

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

Besides the operations of scans and integrity monitoring, the API has `GET /api/v1/security/findings`, `POST /api/v1/security/findings/{id}/state`, `POST /api/v1/security/findings/{id}/quarantine`, `GET /api/v1/security/quarantine`, `POST /api/v1/security/quarantine/{id}/restore`, `DELETE /api/v1/security/quarantine/{id}`, `GET /api/v1/security/runs`, `GET /api/v1/security/integrity/report`, `GET /api/v1/security/engines` and `POST /api/v1/security/clamav/signatures`. Each that changes something takes `dryRun` and an `Idempotency-Key`, and is recorded in the audit log.
