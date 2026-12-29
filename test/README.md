# End-to-end tests

This directory is for tests that need a whole Racksail: running against the simulated server, or installed on a Debian 13 machine. Unit tests, golden files and simulated flows live next to the code they test and run with `make check`.

## Layout

| Path | For |
|---|---|
| [e2e/api/](e2e/api/) | The API suite: Go tests that run against a panel at `RACKSAIL_E2E_URL` |
| [e2e/specs/](e2e/specs/) | The browser suite: Playwright tests of the panel, with [playwright.config.ts](e2e/playwright.config.ts) |
| [e2e/pseudo/](e2e/pseudo/) | The pseudo-locale suite, with [pseudo.config.ts](e2e/pseudo.config.ts): the UI in en-XA and ar-XB |
| [e2e/journeys/](e2e/journeys/) | The journeys, with [journeys.config.ts](e2e/journeys.config.ts): what people do with the panel from start to finish, each against a racksail dev of its own |
| [catalog/](catalog/) | The official catalog's apps installed, checked, upgraded and uninstalled on the simulated server; they run with `make check` |
| [budgets/](budgets/) | The harness that holds `racksail dev`, filled with realistic data, to its idle memory, start-up and API latency budgets |
| [qemu/](qemu/) | The harness that installs Racksail on a virtual machine and runs both suites against it |
| [fixtures/](fixtures/) | Shared test data: answers files, and later synthetic servers to migrate from (CWP, cPanel, DirectAdmin, HestiaCP, Plesk, Unraid), zone files, backup archives and recipes |

## Running against racksail dev

```sh
make e2e-local
```

It builds `bin/racksail` with the UI, starts `racksail dev` on 127.0.0.1:7170 with its own data directory, `.dev-e2e`, so it runs next to a development instance, runs the API suite and the browser suite against it, and stops it. `E2E_ADDR` and `E2E_DATA` choose another address and directory. The browser suite needs Chromium once: `npm --prefix test/e2e run browsers`.

To work on the browser tests, run Playwright in [e2e/](e2e/) directly. It starts `racksail dev` itself, or uses the panel at `RACKSAIL_E2E_URL`, which it treats as an installed server unless `RACKSAIL_E2E_DEV=1` says it is a `racksail dev` you started, where everyone is signed in:

```sh
cd test/e2e
npm ci
npx playwright test --ui
```

The suites check what holds for every panel: the API's health, version, document and errors, the UI's security headers, that it loads nothing from other origins and starts without errors, that every screen meets WCAG 2.2 AA as far as [axe](https://github.com/dequelabs/axe-core) can tell, on a desktop and on a phone: the first screen, each one the navigation reaches, modules' screens included, the panel's own screens that [screens.ts](e2e/screens.ts) lists, and the page for addresses that don't exist, that the first screen loads within the bundle budget of 250 KB of code and styles compressed, and, where a signed-in session is available, the shell's landmarks, keyboard access and pages. [resources.spec.ts](e2e/specs/resources.spec.ts) takes a webhook through the generic screens: created through its form and change preview, edited, the edit undone from its notification and from its history, its actions run from the command bar, shown on the home screen as needing attention once its deliveries keep failing, and deleted. Each module adds its own flows next to them, and runs axe the same way on what the navigation doesn't reach, such as a detail page or a dialog.

`racksail dev` doesn't rate-limit the person it signs in, since every test acts as that one person. Against a panel that does, suites that open many screens wait for the limit between them ([quota.ts](e2e/quota.ts)) rather than have requests refused.

## Journeys

```sh
make e2e-journeys
```

The journeys are what people do with the panel from start to finish, a file of them for each part of it in [e2e/journeys/](e2e/journeys/): the first-boot wizard with each profile; signing in with a password, a passkey and TOTP; sites from Git and from the catalog, with a domain whose DNS records and certificate come by themselves, deploys, a rollback, and a staging copy pushed live; a mail domain, a mailbox and the domain's deliverability; a database, its user and Adminer, signed in to it; a container app, published, answering through the edge; a virtual machine; a Btrfs mirror and a parity array on the simulated disks, each with a share; a backup scheduled, run, and restored from, a file and a database; migrations from the simulated CWP and Unraid servers, the Unraid one with a Windows 11 VM, a plugin and two share users; the assistant proposing a change set; modules turned on and off; and themes and preferences.

Each journey starts a `racksail dev` of its own with `--fresh`, so it finds the server as a new install leaves it and changes nothing another journey sees. Workers run side by side, each on a port of its own from 127.0.0.1:7370 up (`E2E_JOURNEY_PORT`, or `RACKSAIL_E2E_JOURNEY_PORT` when Playwright runs directly), with its data in `.dev-e2e-journey-<worker>`. Before the run, the journeys publish a catalog of their own with the repository's catalog tool, signed with a key made for the run, and `racksail dev` serves stand-ins for the archives its items download (`--downloads`), since the simulated server has no network. The apps answer from the simulated server: a container of `traefik/whoami` at its published port, and Adminer behind its PHP server, which the edge reaches through `racksail dev`. The migrations sign in to `racksail dev`'s simulated servers with the demo passwords the migration module's documentation lists, and the assistant answers from a model provider that follows a script ([provider.ts](e2e/journeys/provider.ts)), so the journey knows what the model asks for. A journey that fails leaves its trace, a screenshot and the panel's log in Playwright's report in `build/e2e-journeys`. The journeys' own tools have tests that run with `make check`.

To run one journey while working on it, build `bin/racksail` with the UI first:

```sh
make build
cd test/e2e
npx playwright test --config journeys.config.ts journeys/backups.spec.ts
```

## Visual regression

With `RACKSAIL_E2E_VISUAL=1`, as CI runs `make e2e-local`, the browser suite also takes a screenshot of every screen the navigation reaches, on a desktop and on a phone, and compares it with the baseline in `e2e/specs/__screenshots__/`. A screen that looks different fails the run, and Playwright's report shows the baseline, the new screenshot and their difference. [visual.spec.ts](e2e/specs/visual.spec.ts) pins what changes from build to build, such as the Go version the panel reports and the browser's clock, and leaves out `<time>` elements; anything else that differs from run to run belongs there too. A baseline is named after its screen's path, except where the path holds an ID, which a panel makes afresh each time it starts: [screens.ts](e2e/screens.ts) names such a screen, like your own user's page, with a word in the ID's place, so its baseline is found on every run.

The baselines are rendered on CI's Linux runner, the only place the comparison runs. When a change alters screens on purpose, run the **Screenshots** workflow on its branch: it renders the screens there with `make e2e-screenshots` and commits the new baselines, whose differences the pull request then shows. Until the first baselines are committed, the suite compares nothing and CI says so.

## Pseudo-locales and right to left

```sh
make e2e-pseudo
```

It builds the UI with two pseudo-locales next to English and checks every screen in each, on a desktop and on a phone, against a `racksail dev` of its own on 127.0.0.1:7270:

- **en-XA** accents every letter of every message, puts it in brackets and makes it a third longer. Any unaccented word left on a screen, apart from what the API sent, didn't come from a message catalog. Text a third longer must neither make the page scroll sideways nor get cut off without an ellipsis.
- **ar-XB** makes every word read right to left, and since the UI takes it for Arabic, the whole panel lays itself out right to left. The suite checks that each landmark sits where it would left to right, mirrored, and that nothing overflows.

[e2e/pseudo/pseudo.mjs](e2e/pseudo/pseudo.mjs) rewrites the messages, leaving their arguments, plurals and tags alone, and [e2e/pseudo/serve.mjs](e2e/pseudo/serve.mjs) builds the UI with them from a copy of `ui/` in `build/pseudo/`, so the source tree stays as it is. `make check` runs the rewriter's own tests over every catalog the UI has. Playwright's report, in `build/e2e-pseudo/`, has a screenshot of every screen in both pseudo-locales; CI keeps it for two weeks. What the API sends is shown as it is and doesn't count. Other text that isn't words to translate, such as a key's fingerprint the UI works out, goes in an element with `translate="no"`, which the suite and browsers' translators both leave alone.

## Budgets

```sh
make budgets
```

It builds `bin/racksail` with the UI and runs `go run ./test/budgets`, which holds `racksail dev` to Racksail's resource budgets in three scenarios, each with a data directory of its own:

| Scenario | Modules | Data | Idle memory |
|---|---|---|---|
| `core` | every module off but the network, which is always on | 3 admins, 100 accounts with an owner each, and the panel's own settings: a webhook, a notification channel, notification preferences, a policy, sign-in rules, an SMTP relay, a theme, a bridge and a route | under 100 MiB |
| `web` | web hosting on, the other modules off | the same admins, accounts and settings, each account also with 3 static sites, and a PHP shop in the first | under 250 MiB |
| `everything` | every module on | the same, each account also with what it has in every module, from its hosting plan, DNS zone and records, mail domain, mailboxes, aliases and filters to its database, SFTP user, SSH access, site check, analytics, performance profile and assistant allowance, and each module's server-wide resources | under 500 MiB |

The memory targets are decision R5's ([decisions.md](../docs/architecture/decisions.md)). For each scenario the harness starts the panel on an empty data directory, turns the scenario's modules on, and adds its data through change sets as people would (`seed.go`): the server-wide resources first, then those that need them, then the first account alone, since it sets up what the others share, the other accounts, and what only the first has, such as its archive. It waits for the jobs and reconciles each stage starts, and checks that the panel carried out every change set before it goes on, and once everything is in, that no job failed: a job that did leaves the data short of what the report says it holds, so it fails the run, unless it failed through a fault of the product's own that the harness names until it's fixed (`faults` in `budgets.go`), which the report lists without failing on it. A job that fails through an error of the panel's own only says that something went wrong on the server, so a fault names the error racksail dev logs for the job as well as the job's type, and a job of that type whose logged error is anything else, or holds anything else, fails the run; the report gives each failed job with the error the panel logged for it (`joblog.go`). Then it starts the panel again with that data and, once it's idle, and with the monitoring module on, once the module has recorded two minutes' metrics, since the series there are to read grow with each minute it records:

1. holds both starts to 5 seconds, from starting the process to the panel answering its health check. A check that fails doesn't count against the start, since the simulated machine lacks some of what checks look for, but the report names it: the restic check fails once there is a backup destination, as `racksail dev` downloads no single-file tools,
2. times every list and get in the operations catalog, histories among them and streams aside, 20 times each after two requests that warm the path up. A read's path parameters take their values from the panel's own lists, as a screen gets them, so a kind's get and history are timed on the first three resources its list answers with, and a read below another's path on what that list gives. Each must answer within 100 ms at the 95th percentile, since every screen answers within that (principle 8 in [overview.md](../docs/architecture/overview.md)). A read over the budget is timed again on the same paths once the rest are, and the second time counts: a runner busy with something else for a moment slows every request a read sends while it is, and a slow read is slow both times. The report gives both times of every read it timed again,
3. holds the latency round to the data: a kind's get or history that had nothing to get though its module is on, or a read that answered with an error, fails the run, unless the data can't fill the kind in `racksail dev` (`unfilled` in `seed.go`: add-ons, a second server, downloads it can't make), or only modules that are off would (`needsModules`, such as the certificates mail asks for). The report lists every read it didn't time, with why: those that ask beyond the server, such as outside name servers (`beyond` in `latency.go`), those of modules that are off, kinds the data leaves empty, reads with nothing to read, such as a webhook's deliveries before any was sent, and reads whose parameters no list gives. Reads that aren't lists or gets, such as exports, downloads and checks that ask the network, aren't held to the budget, and nor are the gets that programs read rather than screens, such as a Prometheus server's scrape (`scraped` in `latency.go`), which the report lists as not timed,
4. lets the panel settle for a minute, long enough to give back the memory the work before took (`releaseIdleMemory` in `cmd/racksail/memory.go`), then samples its memory five times, ten seconds apart, and holds the median to the scenario's target.

On Linux, a sample is the process's working set: the harness clears its pages' referenced bits (`/proc/<pid>/clear_refs`), waits the ten seconds, and adds up from `/proc/<pid>/smaps` its anonymous memory, which a Go heap holds whether it touches it or not, and the pages of its binary and other files it touched meanwhile. The [virtual machine harness](#installing-on-a-virtual-machine) reads each service's cgroup instead, without its file cache, which comes close: it counts the kernel's memory for the service, but not the few pages of files the service touches as it idles. Where the bits can't be cleared, every resident page counts. On macOS it reports the physical footprint `vmmap` gives instead, without holding it to the target, since macOS counts memory differently. CI runs `make budgets` on Linux in the **Resource and performance budgets** job of [ci.yml](../.github/workflows/ci.yml), and keeps its report for two weeks.

The report, in `build/budgets/`, gives each check's measurement against its budget, as `report.txt` and `report.json`, next to each scenario's panel log, `<scenario>.log`. A missed budget, or a run that stops before it has measured everything, fails `make budgets`. `BUDGETS_FLAGS` passes options on: `-scenarios core,web` runs only those, `-settle`, `-samples` and `-every` change the memory measurement, `-requests` how often each read is timed, and `-keep` keeps the data directories, whose paths it logs.

The UI's budgets are held by `npm run build`, which `make check` runs: the first screen's 250 KB, which the sign-in page has too, and each module's, 20 KB compressed for its rest and 200 KB for each of its screens, with the words it may load, beyond the shell and the rest ([conventions.md](../docs/architecture/conventions.md)).

## Installing on a virtual machine

```sh
make iso                        # builds dist/racksail-<version>-amd64.iso in a Debian container
make e2e ISO=dist/racksail-0.0.0-dev-amd64.iso
```

The harness, `go run ./test/qemu`, does what a person would:

1. creates empty disks, an SSH key, and a USB stick labelled `RACKSAIL` with `answers.yaml` at its root, made from an answers file in [fixtures/answers/](fixtures/answers/) with the harness's key and the machine's disks put in,
2. boots the ISO, from which the installer finds the answers file and installs unattended; the install ends when the installer reboots, which ends QEMU's first run. Every console of the image shows the install's progress, the serial console the harness reads included, so when the installer stops to wait for someone at the console, because it found no answers and asks its questions instead, the answers didn't pass its checks, a step failed or the answers leave the restart to someone, the harness stops at once with the console's last lines, and keeps the log the installer left on the stick as `racksail-install.log`. It watches for the lines the installer says before it waits, which both take from `ConsoleWaits` in [internal/installer/image.go](../internal/installer/image.go),
3. boots the installed system without the ISO, waits for the panel's health endpoint and for SSH, and checks that the server's screen shows Racksail's status screen, reading it through the kernel's copy of the first console and saving it as `console-tty1.txt` (answers whose admin signs in with a password skip this, since their sudo asks for it),
4. waits until each of Racksail's services runs nothing but its own process, since what a service runs counts against it, and on its first boot the agent installs what the server needs through apt; then lets the server settle for a minute and measures what Racksail's own services hold: the memory of each service in `racksail.slice`, as its cgroup counts it, without the file cache, active or not. A file's pages count against the service that read them first, so one service would carry most of the binary they all run, and after the first boot the agent would carry apt's lists and caches, pages an idle server with memory to spare never ages. The median of five samples must stay under the idle memory budget, 100 MiB with every module off (decision R5 in [decisions.md](../docs/architecture/decisions.md)),
5. runs the API and browser suites against the panel through a forwarded port, with `RACKSAIL_E2E_INSECURE=1` for the panel's own certificate and, on a machine QEMU emulates, `RACKSAIL_E2E_PATIENCE=4`, which has them wait four times as long,
6. with `-pool`, makes a pool on the machine's last disk the way a person does: it signs in to the panel as its first admin, the installer's, who has only an SSH key and chooses a password with a link from `racksail console reset-password`, or on a [server that was converted](#servers-people-already-have) one it makes with the setup code; turns the storage module on; checks that the panel lists the disk as free; makes a Btrfs pool of it; and checks on the server that the pool is mounted from that disk. Then a folder that lies directly on the pool, in no subvolume of its own, as the shares of a pool that came from another server do, is backed up to the same pool and restored, as `-backups` does with one of the server's: from a snapshot of everything that lies there, the backups themselves and another folder included, which has to stay as it is. With `-pool-type zfs` it allows ZFS in the storage module's settings first and makes a ZFS pool, which has the server turn on Debian's `contrib` for ZFS alone, install the kernel's headers and ZFS, whose module DKMS compiles, and load it; then it checks that the pool is online and mounted from the disk, that DKMS compiled the module for the kernel that runs, and that apt would install nothing else from `contrib`. It comes after the suites, which test a panel nobody has signed in to yet. The simulated machine `racksail dev` runs on can't stand in for this: how a disk names itself depends on how it is connected, and a new filesystem takes a moment to show, both only on a real kernel, as are Debian's archive, apt's pins and the compiler,
7. with `-parity`, signs in the same way and makes a parity pool of the machine's last three disks, two for data and one for parity; stops a sync of a large file on its way, when the pool's page must say how far it is, and has it go on, when the page must take that back by itself; writes a file to the pool and has the pool's sync service sync it; changes 64 bytes of the file on its data disk, keeping its size and times, as a disk that rots does; and has SnapRAID scrub the blocks no scrub has checked yet, with the pool's own `racksail parity-run`, since the pool's scrubs check only blocks a day old or more. Once a change of the pool's settings has the panel look at it again, the pool's page must list the file as damaged, and **Repair damaged files** must give it back as it was written and leave nothing damaged. Then a bit of SnapRAID's list of the pool's files is flipped, as failing memory does: in the copy SnapRAID reads, which the next sync must do without and write anew, and then in the copy on every disk, which the pool's page must say. **Build parity from scratch** must leave the pool healthy, and its new parity must repair the file when it is damaged once more. Then one of the data disks is filled, and new files, new folders and moves must go on on the other. Last, a folder of the pool is backed up, lost and restored while the backups' staging has room for less than half of it: it must come back as it was, with a file's second name and what is noted beside its data, and leave nothing on the pool's disks. Nothing else stands in for this: SnapRAID's log, mergerfs, the pool's confined services and the disks are the real ones,
8. with `-site-mail`, signs in the same way, turns mail and web hosting on, opens two accounts with a mail domain each, gives the first a mailbox and a PHP site, and has the site send from inside its sandbox, as **Run a tool** runs PHP: what it sends with `mail()` and with the `sendmail` in its path arrives in the mailbox tagged with its account, what claims the other account's domain is refused, Postfix's own `sendmail` fails at once, and with Postfix stopped `mail()` fails at once too. The account's shell sends too, joined as an SSH sign-in to its shell login would join it: what PHP's `mail()` and the `sendmail` in the shell's path send arrives the same way, and Postfix's `sendmail` fails at once there as well. Other machines use the mail server too, which the harness stands in for at ports QEMU forwards: one hands over a message as another mail server does, and is refused mail for elsewhere and for a mailbox that isn't there; one signs in as the mailbox's owner to send, and is refused the other account's domain; and the mailbox is read over IMAP, POP3 and JMAP. Nothing else stands in for this: the sandboxes, Postfix, Rspamd and Cyrus are the real ones,
9. with `-backups`, signs in the same way, turns backups on, and has a folder backed up twice to a place on the server, changed in between. It holds what a backup could get wrong: names that a shell, systemd or restic's patterns could read as something else, owners the server has no names for, something noted beside a file's data, a file from years ago, links, and folders that are Btrfs subvolumes, which a snapshot of what is around them shows as empty. The log of each backup must say how it read the folder: the first from snapshots, and the second as it is, since systemd can't be given a name like that of its subvolume. Each backup has to come back as it was once the folder is lost, with the dates, the owners and the permissions, and then one file on its own. On Btrfs, a restore also replaces what changed since the newest backup, and what it replaced is put back from the snapshot it took first. Then an account goes on a plan with 32 MB of disk space, which has its files put into a Btrfs subvolume of their own: writing 48 MB into its site must fail, and work once the plan gives it 1 GB. The account is backed up, its site lost and restored, and then replaced and put back, too. After all that nothing is left of the backups' own snapshots and of what the restores brought back on the way, and the agent lists every subvolume on the disk as `btrfs` describes each, one with a name that looks like more of a list and one inside that included: where it is, whether it is read-only, and when it was made, which decides when the daily clean-up deletes a snapshot. The simulated server can't stand in for this, as it has neither restic, nor systemd's mounts, nor Btrfs,
10. with `-kernel-errors`, has the kernel log an error that can mean failing hardware: as root, it writes a page fault the kernel couldn't handle, at a made-up address, to `/dev/kmsg`, with `kernel:` in front, since journald names what is written there after its first word and Racksail counts only the lines named kernel. Signed in the same way, with the monitoring module on, it waits for the warning of kernel errors, which the panel looks for every five minutes, and checks that it names the line and that the inbox shows it; then it dismisses the warning, and checks that the warning and its inbox item are gone and stay gone through the panel's next look. `racksail dev` can't stand in for this either: only journald, reading a real kernel's log, says which lines are the kernel's,
11. with `-assistant-terminal`, signs in the same way, turns the assistant on and sets up an [assistant terminal](../docs/site/src/content/docs/modules/ai.md) for the admin: the server installs the program from its vendor's repository, signed with the key Racksail pins, and accepts the vendor's terms for it. It opens the terminal as the panel's page does, answers what the program asks with Enter, and waits until it shows the link people sign in at, which is as far as anyone gets without an account of the vendor's. Then it removes the terminal, which must leave neither the package and its repository nor the user it ran as. The logs have what the package put on the server, in `assistant-terminal.txt`, and what the program showed, in `assistant-terminal-screen.txt`. `racksail dev` has a stand-in for the program: only the real one says whether it runs in its sandbox and takes what the panel starts it with. Since this accepts terms, CI does it only when whoever starts the workflow by hand asks for it,
12. with `-power`, signs in the same way, last of all, and opens the panel from a device that was given the file of the server's own certificate authority, and that trusts nothing else: every name and address the authority says it vouches for must open without a warning, among them the address the server has in QEMU's network. Then it has the panel restart the server, waits until the server has started anew, with another boot ID, and checks that the panel answers, that whoever was signed in still is, and that the same device still opens it. Last, it has the panel turn the server off, which ends QEMU. The server's logs are collected before that. `racksail dev` can't stand in for this: its server only says that it restarted,
13. saves everything to `build/e2e/logs/`: both serial consoles, QEMU's output, the answers it used, the memory samples, the suites' output and Playwright's report, and from the server its journal, Racksail's units, disks and network. When the panel never answers, the harness still signs in over SSH, giving it two more minutes if the boot's time is spent, and collects the server's diagnostics before it stops. When QEMU itself stops, nothing waits for the server any longer, and the run fails with what QEMU said last.

Options choose the machine: `-arch amd64|arm64`, `-firmware bios|uefi|secureboot`, `-disks N`, `-disk-bus virtio|sata|nvme`, `-answers FILE`, `-memory`, `-cpus`. With `-firmware secureboot` it boots OVMF with Microsoft's keys enrolled, which enforces Secure Boot, so the installer image only boots when its shim, GRUB and kernel are signed, and then checks that the installed system booted with Secure Boot on too. `-memory-budget MiB` and `-settle` change the idle memory check, and `-memory-budget 0` skips it. `-pool` needs a disk the system leaves empty, so it takes one more than the answers' layout does: `-disks 2` with a single system disk, `-disks 3` with a mirror. `-parity` needs three, so `-disks 4` with a single system disk. `-keep` leaves the machine running after the suites, and prints how to reach it, and with `-pool`, `-parity`, `-site-mail`, `-backups`, `-kernel-errors` or `-assistant-terminal` also the panel's admin and the file that holds their password. It doesn't go with `-power`, which leaves no machine to keep.

The harness gives disks to the installer as `/dev/disk/by-id/` paths, so a USB stick or the CD-ROM can never take a disk's name. It needs QEMU, `qemu-img`, the UEFI firmware (`ovmf`, `qemu-efi-aarch64`), `dosfstools`, `mtools` and OpenSSH, and runs fastest on Linux with KVM; on macOS it uses Hypervisor.framework for guests of the Mac's own architecture. CI runs the installs from the ISO, the conversion and the package install every night, on the matrix in [.github/workflows/e2e.yml](../.github/workflows/e2e.yml), the package install also on a pull request that changes `go.mod`, and the upgrade tests before every release, nightly builds included (features.md, section 37).

## Running from a USB stick

```sh
make usb                        # builds dist/racksail-<version>-amd64-usb.img.xz in a Debian container
go run ./test/qemu -usb-image dist/racksail-0.0.0-dev-amd64-usb.img.xz
```

With `-usb-image` the harness writes the image to a USB stick, gives the stick an SSH key to sign in with, and starts a machine with empty disks from it. It then takes the server through what happens to one (decision R6 in [decisions.md](../docs/architecture/decisions.md)):

1. it starts as a new server, and its data moves to a pool, then to another one of the type `-usb-pool` gives: `btrfs`, `mdadm` or `zfs`, which it compiles first,
2. it keeps its settings across a restart,
3. its stick is pulled out while it runs, a setting changes, and the stick gets it once it's back,
4. with `-usb-update DIR`, the files of another image, it updates to that, refuses to stay with one that doesn't work, and goes back to the first,
5. it makes a spare stick and starts from that alone,
6. it comes back on a new stick from its pool, with ZFS only when `-memory` is 3400 or more, which it takes to compile it there,
7. it starts without its pool, waits, and goes on once the pool's disks are back, and starts with a pool that lacks one disk,
8. the panel's settings come back from a copy onto a new stick and a new disk.

It restarts and turns the server off from the panel, as a person does, except where the server still runs a release whose panel can't. After every start it checks that no service failed, that the server has its name, that its own data doesn't show in the pool's place, and that nothing holds the stick, so that it can be pulled out, and writes down the memory in use and how long the start took. `-stick-size` is the stick's size in GB.

`-usb-older` says that the image is an earlier release's. Its server gets what people have by the time they update, and what they move a NAS for: four disks of another system. The first has odds and ends, the next two have films that are years old and belong to nobody on the server, and the last had the parity of those two. The server turns on what the **Home server** profile has and takes the disks in as the storage page does: the first one, read-only for everything but the server's own data, which moves there, and the two with films as a pool that it then makes writable and gives the last disk for its parity. A bit of SnapRAID's list of their files is flipped, as failing memory does. After every step from then on the disks must hold what the other system left, byte for byte, with its owners, permissions and dates, and a sync must bring their parity up to date. What follows depends on what the server is updated to:

- with `-usb-update DIR`, the files of a newer image, it is updated to that, goes back and is updated again, and has its parity built from scratch. With `-usb-media` it then shares the folder with the films, which is on both disks, where it is: the harness reads every film and writes a file with `smbclient`, as a computer beside the server does, Jellyfin comes from the catalog without a domain, must open from the harness at the port of the server it gets instead, with the panel's certificate, and must find the same films in the share, and an app that gets the whole pool with the server's own data must find nothing of that data. Last, the server starts from a spare stick, comes back on a new one with the newer image, and loses its disks and gets them back.
- with `-usb-release DIR`, the files of a newer release as the release workflow signed them, the harness serves these as a [mirror](../docs/site/src/content/docs/install/updates.md) does, and the server finds the release there by itself, checks its signature and installs it while it goes on running. It is sent back with **Roll back** and must stay on the release it had, after a restart too. Asked to, it installs the release again, puts the release's image on its stick by itself, and starts from that.

CI runs the first every night, from the newest release's image to what `main` has, and the release workflow the second before it publishes anything, from the newest images of the releases that `go run ./packaging/release usb-releases -before VERSION` lists. [release-image.sh](qemu/release-image.sh) downloads such an image and checks its signature:

```sh
make cross VERSION=90.0.0-dev BIN=bin/next PLATFORMS=linux/amd64
iso/in-container.sh --usb --binary bin/next/racksail-linux-amd64 --version 90.0.0-dev --out build/next
go run ./test/qemu -usb-image "$(test/qemu/release-image.sh v1.2.4 build/earlier)" -usb-older -usb-media \
  -usb-update build/next/racksail-90.0.0-dev-amd64-usb
```

`make usb` builds a whole Debian system, which takes a few minutes. With `USB_FLAGS="--debian dist/racksail-0.0.0-dev-amd64-usb"` it takes that from an image built before and only packs Racksail anew.

## Servers people already have

With `-cloud-image` the harness boots one of Debian's cloud images instead of the ISO, with a cloud-init seed that creates the admin it signs in as, and sets the server up one of two ways:

- `-binary bin/racksail-linux-amd64`: the seed downloads the binary from the harness and converts the server with `racksail install --convert`, as the install script does.
- `-deb dist/racksail_<version>_amd64.deb`: the harness waits for cloud-init, downloads the package onto the server and installs it with `apt-get install`, as people install the Debian package. Before the suites, it removes the package with `apt-get remove`, checks that Racksail's services stopped, installs the package again and checks that they come back enabled and running, with the certificate authority the server had, so its state survived. apt's output is in the logs as `apt-remove.txt` and `apt-reinstall.txt`.

`make cloud-image` downloads Debian's image into `build/cloud/` and checks it against Debian's published checksums: the amd64 one, or with `CLOUD_ARCH=arm64` the arm64 one, `build/cloud/debian-13-genericcloud-arm64.qcow2`. The harness takes the machine's architecture from the image's name. CI converts both every night; its arm64 runners have no KVM, so that machine runs emulated, with `-boot-timeout 1h`.

```sh
make cross deb cloud-image
go run ./test/qemu -cloud-image build/cloud/debian-13-genericcloud-amd64.qcow2 -deb dist/racksail_0.0.0-dev_amd64.deb -version 0.0.0-dev

make cross cloud-image CLOUD_ARCH=arm64
go run ./test/qemu -cloud-image build/cloud/debian-13-genericcloud-arm64.qcow2 -binary bin/racksail-linux-arm64
```

With `-binary`, `-lose-server` tries the worst that can happen to a server instead of running the suites. The server gets a pool on a disk of its own and a share on that, an app that reads the share and keeps something of its own, and an account with a site and a database. It backs all of it up over SFTP to the machine the harness runs on, where an SSH server of the run's own takes its files. More is written everywhere, and then the power goes, and with it the disk the system is on. A new server with another name gets the pool's disk and is restored the way someone does it who kept the key: the panel lists the backups there and restores the newest, and becomes the old server's, whose admin is signed in still. Everything the old server had must come back by itself and be ready, the data as it was backed up, and what is on the pool as it was last written. The app may never have started without its data, no warning may have come up on the way, such as that something was changed by hand or that a database failed because its server wasn't installed yet, and the next backup has to work. The simulated server can't stand in for this, since a new system first needs the old one's packages, users, file systems and services, each in its time, before its data fits in. It needs OpenSSH's server beside the rest, and CI does it every night:

```sh
make cross cloud-image
go run ./test/qemu -cloud-image build/cloud/debian-13-genericcloud-amd64.qcow2 -binary bin/racksail-linux-amd64 -lose-server
```

## Upgrades

`-upgrade-from` names an earlier release's package. The harness installs it first and checks it: the panel must report a version older than `-version`, and the agent, the panel and the edge's socket must be enabled and running. Then it installs `-deb` over it with apt, as an upgrade, and checks that

- the panel comes back reporting `-version`,
- whoever signed in before still is, so the panel's state carried over,
- the server has the certificate authority it had, so devices that trust it don't warn again; a server that comes from a release without one, before 0.2.0-beta.5, has to get it,
- its services are still enabled and running,

before it runs the suites against the upgraded server. apt's output from both installs is in the logs, as `apt-install.txt` and `apt-upgrade.txt`.

```sh
gh release download v1.2.4 --pattern 'racksail_1.2.4_amd64.deb*' --pattern 'SHA256SUMS*' --dir build/earlier
go run ./test/qemu -cloud-image build/cloud/debian-13-genericcloud-amd64.qcow2 \
  -upgrade-from build/earlier/racksail_1.2.4_amd64.deb -deb dist/racksail_1.3.0_amd64.deb -version 1.3.0
```

The release workflow runs this before it publishes anything, from the newest earlier release on the new release's channel and from the newest stable release, each downloaded from GitHub Releases and checked against its signature and checksum first; `go run ./packaging/release previous` picks them. Servers that run from a USB stick have [a test of their own](#running-from-a-usb-stick) there.

## Trying an app

`-app` names the folder of a catalog item, and the harness tries that item on the server instead of running the suites. With `-app-from`, the folder of the same item as people have it now, it tries the update too.

```sh
make cross cloud-image
go run ./test/qemu -cloud-image build/cloud/debian-13-genericcloud-amd64.qcow2 -binary bin/racksail-linux-amd64 \
  -app build/update/apps/jellyfin -app-from catalog/apps/jellyfin
```

It gives the machine 2 GB of memory and 16 GB of disk beyond what the recipe requires, signs in to the panel as the first admin, and gets the server ready: it turns on the modules the recipe requires, adds a catalog with the item, which it signs with a key of its own and serves itself, and makes what the install test names: a share on a pool, a database or the MariaDB server for one, a DNS zone, a website or a place for backups. A website, and what tunes one, goes into an account, any other item onto the server. Then, with the values of the install test, it

1. installs the item as `-app-from` has it, upgrades it to the new one and uninstalls it with its data. An item whose recipe leaves upgrades to people skips this, and so does one whose earlier version doesn't install any more, which the logs say,
2. installs the new one afresh, as the next person gets it, and uninstalls it.

After each install and upgrade, which end with the recipe's health checks, it waits until every container runs and passes its own health check, and a minute later checks that none of them stopped and started again and that the recipe's health checks still pass. What the install left to be made after it, such as a runtime the server compiles, is waited for first. The real images run here, from their registries, which the simulated server can't do.

A database server is used too, since being well says little about it: on the server it installed, the harness makes a database with its user for an account, imports a file with a table, a view, a function, a trigger and, for MySQL's family, an event, and reads and changes the data as that user, over the server's socket and its port. It restores a dump, imports an export, restarts the server and moves it to its engine's next version, when there is one, and looks at the data after each. Another user of the system must not get in as the server's administrator.

A website's scheduled jobs, its framework's included, are run once each, as the panel's **Run now** does. Most run once an hour or less often, so the trial would be over before the first of them, and a site answers its visitors just as well while one fails.

How it went is in the logs as `app.json`: whether the item passed, and what it failed at and why, with the end of what the container or the job printed. A run that fails before the item is tried, as when the server doesn't boot, writes none, since that says nothing about the item. The containers and their output are in `containers.json` and `container-logs.txt`.

Every new version of what the catalog's recipes install is tried this way before people get it, and so is every new release of what Racksail's modules pin, such as PHP, MySQL and restic. The workflow [trials.yml](../.github/workflows/trials.yml) does it, and [Updates](../catalog/README.md#updates) says what comes before and after.

### Programs that come with Racksail

Some modules install a program of their own to do their work. The catalog has no items of those, so the [vendors workflow](../catalog/README.md#what-racksails-modules-install) makes one for a trial, of the version of the program's release. Once it's installed, the harness has the module do with its program what people have it for, and checks that the server runs that very release:

| Program | What the trial does |
|---|---|
| restic | backs a folder up twice, deletes the backups that aren't kept any more, checks the rest, and restores each into an empty folder, where everything has to be as it was, and then one file of it on its own |
| Headscale | has devices with Tailscale join the mesh network, and talk to each other through Headscale's relay and their own tunnel |
| Litestream | changes something in the panel, and looks for it in the database that the standby server restores |
| oha | loads a site, which has to answer every request that oha sends before its time is up |
| llama.cpp | measures how fast a model answers, and asks the assistant something |
| wsdd | looks for the server on its network the way Windows does |

Servers get a new release of these by updating Racksail. With `-binary-from`, the harness sets the server up with the racksail named there, installs `-app-from` and uses the program, and then updates the server to `-binary`. The new release has to go on with what the one before left, such as its backups, and is used again. After that the item is installed afresh, like any other.

An item that needs another server of the cluster, as Litestream's does, gets a second machine with as much memory as the first. It joins the first one's cluster, and is updated after it, as people do it. Until then, its older Litestream has to restore what the new one writes.

```sh
make cross cloud-image
mkdir bin/before && mv bin/racksail-linux-amd64 bin/before/
go run ./catalog/updates find -vendors -item restic -now   # pins restic's new release here, and writes the items
make cross
go run ./test/qemu -cloud-image build/cloud/debian-13-genericcloud-amd64.qcow2 \
  -binary-from bin/before/racksail-linux-amd64 -binary bin/racksail-linux-amd64 \
  -app build/updates/new/runtimes/restic-trial -app-from build/updates/old/runtimes/restic-trial
```

## Rules

- Fixtures are synthetic. Nothing here comes from a real server, customer or mailbox.
- Every migration source has fixtures, and every parser that reads outside input has a fuzz test next to its code.
- Tests clean up after themselves and don't depend on the order they run in.
- Answers files in [fixtures/answers/](fixtures/answers/) are ones the installer accepts, and those in `invalid/` each break one rule, with part of the error it must cause on a `# want:` line; `go test ./test/fixtures` checks both.
