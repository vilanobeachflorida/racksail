---
title: "Monitoring and analytics"
description: "Metrics, logs, the event timeline, alerts, site analytics, bot controls, security events and update tracking."
---

The monitoring module shows how the server and everything on it are doing. It records metrics for the server, every account, site, app, VM and service, keeps logs you can search and follow, checks that what should answer does, warns you before a disk fills up, counts your sites' visitors without a tracking script, and tells you about security updates and known vulnerabilities. Open **Monitoring** in the sidebar: the overview puts what needs your attention first, an alert that fires before a warning.

Monitoring runs inside the panel and installs no software. While it is on it reads the server every minute; it downloads the regional internet registries' address lists once a week for visitors' countries, and asks [osv.dev](https://osv.dev) about the runtimes your sites use once a day. While it is off it makes no network calls at all.

## The overview

![The monitoring overview: the server's CPU and memory, every service working, no alert firing and no early warning, and a chart of its CPU and memory over the last hour](../../../assets/screenshots/monitoring.png)

**Monitoring** shows the server now: its CPU and memory, its disks and how full they are, how many services and checks there are and how many are down, the alerts that fire and the early warnings that hold. Under it are charts of the server's CPU, memory and load over the range you pick, with the events of the timeline drawn over them, so a deploy or a restart lines up with the spike it caused. **What uses the most** lists the sites, apps, accounts and services taking the most CPU and memory. Everything on the page updates by itself as monitoring records new values.

Account owners see the same screens with what is theirs: their sites, apps and services, their checks and alerts. The server's own metrics, logs and security are for its admins.

## Metrics

Every minute, monitoring records:

- **The server**: CPU, load, memory and swap, how long tasks wait for a CPU, memory or the disks (pressure), what each disk reads and writes, what each network interface sends and receives, and how full each filesystem is, in space and in inodes.
- **What runs**: the CPU, memory, disk reads and writes, tasks and memory pressure of every account, site, app, VM and service, read from the control groups systemd keeps for them.
- **The edge**: each site's and app's requests, bandwidth, server errors and response times.
- **Each module's own figures**, such as a database server's connections or the mail queue's length, from every module that is on.

On a [cluster](../cluster/), what the edge of every server serves is counted: a site that runs on another server has its requests, bandwidth and analytics read from that server's edge and its access log. The server's own metrics, what runs, and the journals are those of the panel's own server; the Cluster module records whether each other server answers and how much room it has.

Every account, site, app, VM and other service that runs has a **Metrics** tab that charts what is recorded about it over the range you pick: its CPU, memory, disk reads and writes, tasks and pressure, the edge's requests, bandwidth, server errors and response times for it, the modules' own figures about it, and whether each of its health checks passed and how long it took.

Values are kept per minute for 2 days, rolled up per hour for 90 days and per day after that. Charts of a longer range use the coarser values, each point with its average, lowest and highest value. The settings change how long each is kept.

## The timeline

**Monitoring → Timeline** charts what you choose with every event of the range drawn over it, and lists those events, newest first. Chart the server's CPU, memory, load, swap or pressure, what one of its disks reads and writes, how full one of its filesystems is, what one of its network interfaces receives and sends, anything that runs, with its requests and the modules' own figures about it, or a check. **Chart it** beside a service in **Services** opens the timeline on that service. Choose which events show, from every event to errors only. What a module does, a change applied, a backup that failed, a check that went down, is an event, so the timeline is where you see what happened around a moment. **Search every event** opens the panel's full event log.

## Services and checks

**Monitoring → Services** lists everything that runs: Racksail's own panel, agent and edge, and what every module that is on runs, each with the state of its systemd units, how its health checks go, the CPU and memory it uses, and the resources it needs, such as a site's database. A service is working, partly failing, down, stopped, or asleep until a request wakes it. **Only those with problems** hides the rest.

Each module says how to check what it runs, such as a site answering on its domain, and monitoring runs those checks every minute. A service whose check fails twice in a row is down, which publishes `monitoring.service.down`; it is up again with its first pass, which publishes `monitoring.service.up`, even when the panel restarted in between, and takes the alert off the home screen.

**Checks** are your own: **New check** asks what to check and how often.

| Check | Target | Passes when |
|---|---|---|
| A page | `https://example.com/checkout` | it answers below 400, or the status you expect, and contains the text you give |
| A port | `mail.example.com:25` | it takes the connection |
| A TLS certificate | `example.com:443` | the certificate is valid for the name, and doesn't expire within the days you set |
| A DNS name | `example.com` | it resolves, to the address you expect when you give one |
| A systemd unit | `nginx.service` | it is active, or in the state you expect |

A check is down after the failures in a row it allows, two unless you say otherwise, so one lost packet doesn't count. HTTPS checks also fail when the site's certificate expires within seven days. **Run now** runs a check once and shows what it found. Each check's state, its last run, its answer time and how much of the last day, week and month it was up are on its page, and its **Metrics** tab charts whether it passed and how long its answers took. An account's checks may only reach public addresses, and only the server's checks watch units.

## Logs

**Monitoring → Logs** searches the systemd journal: the server's own, or an account's. Every service of an account logs to a journal namespace of the account's own, kept apart from the server's and from every other account's, so an account's owner reads their logs and nobody else's. Narrow a search to some units, a level and worse, some text and a time range. **Follow new lines** adds lines as they are written, and **Show older lines** reads further back.

Racksail leaves journald's own settings alone until you turn on **Set the journals' limits** in the monitoring settings. From then on it writes how much each journal keeps and for how long as journald's own configuration: 2 GB and 30 days for the server's, 256 MB and 14 days for each account's unless you change them, for every account there is and every account opened later. journald then drops what it kept beyond them, so older lines go the moment you turn the limits on. Turning them off again, or deleting the settings, gives journald back its own settings.

### Access logs

The edge logs every request it answers. Monitoring keeps each site's requests as compressed daily files, 30 days of them unless the settings say otherwise, and the **Access logs** tab searches them: a site's requests in a range, of one status class, with some text in their path, host, address, referrer or user agent. Each entry says what the edge did, such as which class of bot asked, and whether the page cache or the web application firewall answered.

Anyone can make these logs longer by sending requests, so they take only so much of the disk: together a twentieth of it, up to 16 GB, and less when that would leave less than another twentieth free, up to 4 GB. They may always take 256 MB. Past that, the oldest days of whichever site has the most go first, so a flood of requests to one site leaves the others' logs alone. One day of one site takes at most an eighth of it all, and the rest of that day isn't kept. Paths, referrers and user agents too long to be of use are cut short.

## Site analytics

Every site's requests, bandwidth, status codes and response times are recorded from the edge's access log. A site's **Analytics** tab charts them, with how long half and 95 in 100 of its answers took, and how much of its traffic is bots.

**Turn on visitor analytics** on the tab also counts who visits:

- **Visitors**, each counted once a day, by a hash of their address and browser with a random salt of the day. The salt is kept on this server alone, outside the panel's database and so out of every backup, and is thrown away the day after, once the day's last lines are counted: nobody can be followed from one day to the next, not even from a backup, and the analytics keep no address; only the access logs have them, for as long as they are kept.
- **Pages** looked at, which leaves out style sheets, images and other files.
- **Referrers**: the sites visitors came from.
- **Countries**, from the regional internet registries' lists of which addresses are held in which country.
- **Devices**, browsers and operating systems, from visitors' user agents.

A day of a site holds up to 5,000 pages, 1,000 referrers, 1,000 names of bots and a million visitors, as anyone can make them up. What comes after that still counts as traffic.

There is no tracking script and no cookie. Bots and requests the web application firewall blocked aren't visitors. To leave out your own visits, list your addresses under **Addresses whose visits aren't counted**, for one site or, in the settings, for every site. **Turn off visitor analytics** stops counting and forgets what was counted of the site's visitors; its traffic stays. When a site is deleted, its analytics and access logs go with it.

With the [hosting module](../hosting/) on, an account's sites have visitor analytics when its plan includes the **analytics** feature, and turning them on for a site of a plan without it is refused. Analytics turned on before an account moved to a smaller plan keep counting until someone turns them off.

## Bots

A site's **Bots** tab shows who crawls it, by the classes the edge tells clients apart by: people, search engines, AI crawlers and other bots, with each class's share of the requests, a chart by day, and the bots that asked the most, by name. Under **What the edge does with bots**, choose for each class to let them in, limit how many requests a minute one address may make, or block them, and what the site's `robots.txt` says: the site's own, keep AI crawlers out, or keep every crawler out. **Preview the change** shows it as a change of the site, which the edge applies without a reload and you can undo like any other.

The edge knows bots by what their user agents say, from lists of the crawlers it recognizes, and those lists don't cover every AI crawler or bot: one they miss counts as a person when its user agent names no bot. Add it in the site's rules, under **Bots Racksail doesn't know**, as a search engine, an AI crawler or another bot. A name you add counts every client whose user agent contains it, whatever the case, in that class, ahead of the edge's own lists, in what the edge does, in the access log and on the **Bots** tab, and the names added as AI crawlers are also asked to stay out when `robots.txt` keeps AI crawlers out.

## Early warnings

Monitoring looks for trouble on its own, every five minutes, without any rule:

| Warning | When |
|---|---|
| A disk filling up | a filesystem is 95% full, or forecast to fill up within 7 days at the rate it grew over the last week |
| Memory creep | something kept taking more memory over the last day, a quarter more and at least 64 MB, as a leak does |
| A restart loop | systemd restarted a service three times in 15 minutes |
| An error spike | a site answered with five times its usual rate of server errors in the last ten minutes |
| A sign-in attack | 30 sign-ins failed in ten minutes, to the panel and over SSH |
| Sudden outgoing mail | at least 100 messages went out in the last hour, four times as many as usually went out in an hour over the day before |
| Kernel errors | the kernel reported an error that can mean failing hardware in the last 7 days, before a restart too |

A warning shows on the overview and under **Monitoring → Alerts** while it holds, with its forecast for a disk, and is published as `monitoring.warning.raised`, which reaches you as your notification settings say. The settings change each threshold, or leave a warning out.

### Kernel errors

The kernel says in its log when something goes wrong that it can't handle, and some of what it says often means failing hardware. Monitoring warns of:

- **Oopses**, where part of the kernel crashed: its `BUG:` lines, such as `BUG: unable to handle page fault for address`, its `Oops:` lines, general protection faults and `kernel BUG at` lines.
- **Lockups**, where a processor stopped responding: soft and hard lockups, and processors that stalled.
- **Hardware errors** the processor or the memory reported: machine checks, lines marked `[Hardware Error]`, the memory errors ECC memory reports, and memory pages the kernel took out of use.

Failing memory is a common cause of all three, and a server that logs them often freezes next. The warning says how many errors came, when the first and the latest came, and what the kernel logged of the latest, and links to [how to test the memory](#test-the-memory). The lines the kernel prints about one error count once, and lines that only mention such words, such as a program's crash or a note from the firmware, don't count. Its severity is error, or warning when the hardware corrected every error, as ECC memory does.

A server that froze is usually restarted before anyone looks, so monitoring reads the errors of every start the journal kept, not only of the current one. The warning holds until no new error came for 7 days, which the settings change, or until someone who may change monitoring's settings presses **Dismiss** on it under **Monitoring → Alerts**, such as once the memory was tested or replaced. A new error after that raises it again, counting only what came since.

### Test the memory

Everything a server writes to its disks goes through its memory first, so memory that fails damages files without anyone noticing. A memory test runs on its own, before any system starts, so it needs the server for a night:

- A server started from a [Racksail stick](../../install/usb-stick/#test-the-memory) has the test in the stick's menu.
- A server installed on a disk has none of its own. An amd64 server can start from a Racksail stick for the test: [write a stick](../../install/usb-stick/#write-the-stick) on another computer, start the server from it, press an arrow key while the stick shows its menu for three seconds, and pick **Memory test**. The test only reads and writes the memory, never a disk. If the menu goes before you press a key, switch the server off and start it again. Any other memory test that starts from a USB stick works too, on any server.

Let the test run overnight. It goes over the memory again and again until you press <kbd>Esc</kbd>, which restarts the machine. A single error is one too many: test the modules one at a time to find the bad one. If each is fine alone, look in the machine's firmware settings for a profile such as XMP, which runs memory faster than standard, and turn it off. With Secure Boot on, the stick's menu has no memory test, since only signed software starts then; turn it off for as long as the test runs.

## Alerts

**Monitoring → Alerts** shows the alerts that fire, the early warnings, your alert rules and when alerts fired over the last 30 days. **New alert rule** asks when it fires:

- **A metric's threshold**: such as `system.fs.percent` of `/` above 90 for 10 minutes, or a site's `edge.errors` above 50. The value over the window is the average, highest, lowest or latest.
- **A check** or **a service** going down: one in particular, or any of the rule owner's.
- **An early warning**: one kind, or any.
- **Events**: some event types, such as `backups.run.failed` or `*.failed`, at least as urgent as you choose, a number of times in a window.
- **Security**: Debian security updates waiting, or known vulnerabilities in the runtimes.

When an alert fires, `monitoring.alert.fired` is published, and when it stops, `monitoring.alert.resolved`. Both reach people and notification channels by their own [notification settings](../../notifications/): email, webhooks, Matrix, ntfy, Telegram, Discord or Slack, with each person's own choices and quiet hours. Until you choose otherwise, you hear by email about the alerts you may see when they fire; under **Your notifications**, `monitoring.alert.*` among your events tells you when they stop too, and a channel picks alerts up with `monitoring.alert.*` among its events. A rule can also send its alert straight to channels it names, again every so many minutes while it keeps firing, and say nothing when it resolves. **Muted until** holds back its notifications for a while, and add-ons can hold them back too, such as during a maintenance window, with a validate hook at `monitoring.alert.notify`. The alert still fires and shows in the panel. **Send a test** sends the rule's channels a test of its alert.

## Security

**Monitoring → Security** brings together what matters to the server's security:

- **Security events** of the last week: failed sign-ins to the panel and over SSH, lockouts, bans and firewall changes, requests the web application firewall detected or blocked, and malware found.
- **Updates waiting**: every package with an update, Debian's security updates first, listed every six hours. Install them from **Settings → Updates**, or let unattended upgrades do it. Security updates waiting show in the attention inbox, and those waiting more than a week are urgent.
- **Known vulnerabilities** in the runtimes sites use: PHP, Node.js, Python and the others, by the version installed, as osv.dev knows them, with the version that fixes each. Custom builds and runtimes osv.dev doesn't track are listed with why they aren't asked about.

**Check now** looks again right away, leaving out what **Settings → Monitoring** turns off: it never asks osv.dev when the settings say not to, and with both checks off there is nothing to check.

## Prometheus and OpenTelemetry

`GET /api/v1/monitoring/prometheus` answers with the latest value of every metric in the Prometheus text format: the server's, every resource's, the checks', every module's own and how monitoring itself does. Give Prometheus an [API token](../../api/overview/) of a user with the `monitoring.metrics.read` permission:

```yaml
scrape_configs:
  - job_name: racksail
    scheme: https
    metrics_path: /api/v1/monitoring/prometheus
    authorization:
      credentials_file: /etc/prometheus/racksail-token
    static_configs:
      - targets: ["panel.example.com:8443"]
```

To push metrics instead, give an OpenTelemetry collector's OTLP/HTTP address under **OpenTelemetry** in the settings, with any headers it needs, such as an API key, which is kept as a secret. Metrics go to its `/v1/metrics` every minute, or on the interval you set. If the collector stops answering, `monitoring.export.failed` is published and the settings say why, until it answers again.

## Settings

**Settings → Monitoring** keeps its settings in groups, and every change is previewed first:

| Setting | What it does |
|---|---|
| Metrics | How long metrics are kept at each resolution: per minute, hourly and daily |
| Logs | Whether Racksail sets the journals' limits, and how large and how old the server's journal and each account's may get; how many days of access logs are kept; and whether the server's logs are passed to syslog too |
| Visitor analytics | Whether visitors are counted on the sites, and the addresses whose visits aren't |
| Early warnings | The early warnings to leave out, and when the others warn: how soon a disk may fill, how many failed sign-ins count as an attack, how many times the usual server errors and outgoing mail count as a spike, and how many days a warning of kernel errors holds |
| Security | Whether Debian's security updates are looked for, and whether osv.dev is asked about the runtimes' vulnerabilities |
| OpenTelemetry | The OpenTelemetry collector metrics are sent to, the headers sent with them and how often they go |

## Backups

What monitoring keeps is in the server's backups:

- **Access logs**: every site's are kept with monitoring's settings, which monitoring makes with every default the first time it runs, so they are in the server's backups whether or not a site's visitors are counted. Settings someone deletes stay deleted, and until settings are saved again only the access logs of sites whose visitors are counted are backed up: a site's analytics carry that site's access logs in its own backups too.
- **A site's figures**: its traffic by hour and its visitors, pages, referrers, countries, devices and bots by day are dumped with the backup of the site's analytics. Restoring it brings back what was lost and keeps what was counted since: for an hour, or a day's page or country, both have, whichever counted more stays.
- **Checks, alert rules, metrics, warnings and when alerts fired**: they are part of the panel's own state, which the server's backups keep and restoring the whole server brings back.

An account's checks and alert rules also travel in its [account archive](../backups/#account-archives), so an account moved to another server, or brought back from its archive, is watched as it was. A check comes back watching the same site when the site comes back with it, or is still there, as it is when a restore brings back only what was deleted, and on its own otherwise. An alert rule comes back watching the same check, site or service. A rule whose check or site neither comes back nor is still there is left out, and the import lists it, so it never comes back watching everything instead. How things went stays with the server they ran on: checks start their uptime over, and alerts start unmuted and not firing.

A site's visitor analytics travel in the archive too, with whose visits aren't counted, the site's figures and its access logs. They come back counting the site the import brings back, with its access logs, and its figures are loaded within a minute of the import. The archive's access logs are kept beside what the site logs from its first moments back, and searched with them, so a day both have keeps every request of either. A site that is still there, as it is when a restore brings back only what was deleted, keeps the access logs it has, which go further than the archive's, and of its figures, for an hour, or a day's page or country, both have, whichever counted more stays. Analytics are left out, and the import lists them, when the account's plan doesn't include visitor analytics, when their site neither comes back nor is still there, or when the site counts its visitors already.

## Events

Besides the events of its kinds, monitoring publishes `monitoring.alert.fired` and `monitoring.alert.resolved`, `monitoring.check.down` and `monitoring.check.up`, `monitoring.service.down` and `monitoring.service.up`, `monitoring.warning.raised` and `monitoring.warning.cleared`, `monitoring.updates.found` when new security updates are waiting, `monitoring.vulnerability.found` when osv.dev knows a new one, and `monitoring.export.failed` and `monitoring.export.recovered`. Webhooks and automations can follow any of them.

## From the command line and the API

Every screen works through the panel's API, so the same is done with `racksail monitoring` commands, such as `racksail monitoring check list` and `racksail monitoring read-monitoring-logs`, with a site's `racksail web site analytics`, `bots`, `set-bots` and `access-log`, and through `/api/v1/monitoring/...`: `overview`, `metrics` and `series` for what is recorded, `query` for charts, `services`, `logs` and `logs/stream`, `sites/{id}/analytics`, `sites/{id}/bots` and `sites/{id}/access`, `alerts`, `warnings`, `warnings/{id}/dismiss` and `security`. `GET /api/v1/monitoring/stream` sends a pulse whenever monitoring records something new. Changes go through the [change pipeline](../../architecture/change-pipeline/), with their preview and undo.
