<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/logo/racksail-logo-dark.png">
    <img src="brand/logo/racksail-logo.png" alt="Racksail" width="220">
  </picture>
</p>

<p align="center"><strong>Your server, your rules.</strong></p>

<p align="center">
  <a href="https://github.com/vilanobeachflorida/racksail/actions/workflows/ci.yml?query=branch%3Amain"><img src="https://img.shields.io/github/actions/workflow/status/vilanobeachflorida/racksail/ci.yml?branch=main&label=CI" alt="CI status on main"></a>
  <a href="https://github.com/vilanobeachflorida/racksail/releases"><img src="https://img.shields.io/github/v/release/vilanobeachflorida/racksail?include_prereleases&label=newest%20build" alt="Newest build"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0--or--later-007cfd" alt="License: AGPL-3.0-or-later"></a>
  <a href="https://vilanobeachflorida.github.io/racksail/install/requirements/"><img src="https://img.shields.io/badge/Debian%2013-amd64%20%7C%20arm64-a81d33?logo=debian&logoColor=white" alt="Runs on Debian 13, amd64 and arm64"></a>
  <a href="https://vilanobeachflorida.github.io/racksail/"><img src="https://img.shields.io/badge/docs-online-007cfd" alt="Documentation"></a>
</p>

Racksail is a self-hosted server and hosting control panel for Debian 13. It runs websites, email, DNS, databases, apps, containers, virtual machines, storage and backups on your own server, and you manage all of it from one web panel, the `racksail` command, an API or a built-in AI assistant that can run on the server itself.

It's an open source alternative to hosting panels such as cPanel, Plesk, DirectAdmin, CentOS Web Panel (CWP), HestiaCP and Webmin, and to NAS and home server systems such as Unraid and TrueNAS. Migrations bring your sites, mail, apps and shares over from most of them. And it's free, all of it: no paid tiers, license keys, telemetry, ads or upgrade prompts.

<p align="center">
  <a href="https://racksail.com/"><strong>racksail.com</strong></a> ·
  <a href="https://vilanobeachflorida.github.io/racksail/install/download/"><strong>Download</strong></a> ·
  <a href="https://vilanobeachflorida.github.io/racksail/getting-started/try-without-a-server/"><strong>Try it without a server</strong></a> ·
  <a href="https://vilanobeachflorida.github.io/racksail/"><strong>Documentation</strong></a> ·
  <a href="https://vilanobeachflorida.github.io/racksail/getting-started/panel-tour/"><strong>A tour of the panel</strong></a>
</p>

![The panel's home screen: the sidebar on the left, the command bar at the top, a suggestion in the attention inbox, the panel's status, quick actions and recent activity](docs/site/src/assets/screenshots/home.png)

## What it manages

- **Websites**: static, PHP, Node.js, Python, Ruby, Go and container sites, with deploys from Git, staging copies, per-site rules and automatic HTTPS
- **Email**: mail domains, mailboxes, aliases, spam filtering, deliverability checks and webmail
- **DNS**: zones and records with DNSSEC, templates for common mail providers, and secondary servers
- **Databases**: MariaDB, MySQL, Percona Server, PostgreSQL, Valkey and Memcached, side by side
- **Apps**: containers, compose stacks and a catalog of more than 100 apps you install with a preview first
- **Virtual machines**: VMs and system containers through Incus, with consoles in the browser
- **Storage**: disks, pools, parity arrays, network shares and backups with restic
- **Hosting business**: plans, resellers, white-labelling and billing integration
- **Operations**: monitoring, analytics, automations, migrations from other panels, and several servers managed as one
- **AI assistant**: an optional chat beside every screen, with a local model on your server or a provider you choose, or Claude Code with your own Claude subscription

Each area is a module. Modules ship in the binary but install nothing, open no ports and run nothing until you use them, so a server with every module off idles in under 100 MB of memory.

## A look at the panel

| Every change shows what it will do before anything happens | A site, with what it uses right now |
|---|---|
| ![The preview of adding a DNS zone, with the records the DNS module adds to it, the change's risk and the disk it takes](docs/site/src/assets/screenshots/change-preview.png) | ![A site's overview: its state and domain, its memory, CPU and requests, its uptime and where its files live](docs/site/src/assets/screenshots/site.png) |
| **Every site on the server, with how it is doing** | **Monitoring: every service, the server's CPU and memory, and what needs attention** |
| ![Web hosting, Sites: the server's sites, each with its main domain, whether it runs PHP or serves static files, its live release and that it is running](docs/site/src/assets/screenshots/sites.png) | ![The monitoring overview: the server's CPU and memory, every service working, no alert firing and no early warning, and a chart of its CPU and memory over the last hour](docs/site/src/assets/screenshots/monitoring.png) |
| **A catalog of more than 100 apps, each installed with a preview first** | **Backups, with each destination's integrity check and restore test** |
| ![The marketplace showing only apps, with cards for apps such as Ghost, Home Assistant, Jellyfin, Nextcloud, Vaultwarden and WordPress, each with its version and what it does](docs/site/src/assets/screenshots/apps.png) | ![The backups overview: when the last backup ran and when the next one runs, the backup key's fingerprint, a nightly policy whose last backup worked, and a destination that passed its integrity check and restore test](docs/site/src/assets/screenshots/backups.png) |
| **A signed DNS zone, with the records mail keeps in it** | **Mailboxes, with the mail each one keeps against its quota** |
| ![A DNS zone's records, signed with DNSSEC, with the mail records marked as kept for another resource](docs/site/src/assets/screenshots/dns-zone.png) | ![The list of mailboxes, with the mail each one keeps against its quota, its last sign-in and its state](docs/site/src/assets/screenshots/mailboxes.png) |
| **The command bar finds any screen, command or resource** | **Every change, with who made it and how risky it was** |
| ![The command bar open over the home screen, with northwind typed in it, finding a customer's account, database, DNS zone, mail domain, mailboxes and sites](docs/site/src/assets/screenshots/command-bar.png) | ![The Changes screen, listing the changes made to the server, newest first, with who made them and how risky they were](docs/site/src/assets/screenshots/changes.png) |
| **Modules, which install nothing until something needs them** | **The dark appearance** |
| ![Settings, Modules: profiles that turn several modules on at once, and each module's state and the memory and disk it takes](docs/site/src/assets/screenshots/modules.png) | ![The home screen in the dark appearance, with the attention inbox, the panel's status, quick actions and recent activity](docs/site/src/assets/screenshots/home-dark.png) |

## Why Racksail

- **You see every change before it happens.** The preview shows what a change will download, install, start and open, and the memory and disk it takes. Almost every change can be undone afterwards.
- **Your sites don't depend on the panel.** Websites, email, DNS, databases, apps and virtual machines keep running while the panel is stopped or being updated.
- **Everything can be scripted.** Everything the panel does goes through its API, and the `racksail` command covers every operation, so what you can click you can also script.
- **An AI assistant that can stay on your server.** With a local model, nothing you ask leaves the server. The assistant can do only what you're allowed to, and by default it asks before every change.
- **You can bring your sites with you.** Migrations import accounts with their sites, mail, databases and DNS from cPanel, Plesk, DirectAdmin, CentOS Web Panel and HestiaCP. They also bring over an Unraid server's shares, containers and virtual machines, and copy sites, databases and files from any Linux server over SSH.
- **No telemetry.** The panel contacts the internet only for what you can see it doing, such as looking for new releases, and loads nothing from anywhere but your server, fonts included.

## Status

Racksail is in beta, and there is no stable release yet. Try the newest beta on a virtual machine or a spare computer, not on a server you depend on. A server installs new releases by itself at night, and goes back by itself when one doesn't work. Nightly builds of `main` are published too, for testing what comes next. The complete feature list for 1.0 is in [docs/architecture/features.md](docs/architecture/features.md).

## Download and install

The [Download page](https://vilanobeachflorida.github.io/racksail/install/download/) links to the newest release. They are all on [GitHub Releases](https://github.com/vilanobeachflorida/racksail/releases): betas are tagged like `v0.2.0-beta.1`, and nightly builds like `v0.2.0-beta.1.nightly.20261218.60`. Choose the file for where you're installing:

| To install on | Download | Then |
|---|---|---|
| A new machine or a virtual machine | `racksail-<version>-amd64.iso`, or `-arm64.iso` for Arm | [Install from the ISO](https://vilanobeachflorida.github.io/racksail/install/iso/): it installs Debian 13 with Racksail, and erases the disks you choose |
| Hardware that needs non-free firmware, such as some network cards, storage controllers and Wi-Fi | `racksail-<version>-<arch>-firmware.iso` | The same, with Debian's non-free firmware added |
| A USB stick the server runs from, as Unraid does, with every drive bay free for data | `racksail-<version>-amd64-usb.img.xz` | [Run from a USB stick](https://vilanobeachflorida.github.io/racksail/install/usb-stick/): write it to a stick of 8 GB or more, and start the server from it |
| A fresh Debian 13 server, such as a new VPS | `install.sh` | [Convert an existing server](https://vilanobeachflorida.github.io/racksail/install/existing-server/) without reinstalling. Until there's a stable release, run it with `--channel beta`. There's also a Debian package, `racksail_<version>_<arch>.deb`, which doesn't update itself |

Every release also has the `racksail-linux-amd64` and `racksail-linux-arm64` binaries, `SHA256SUMS`, a Sigstore signature for every file, and SBOMs. [Check the download](https://vilanobeachflorida.github.io/racksail/install/iso/#check-the-download) shows how to verify what you downloaded.

Racksail runs on Debian 13 on amd64 or arm64, and needs at least 1 CPU core, 1 GB of memory and 20 GB of disk; 2 cores, 4 GB and 40 GB are better. [Requirements](https://vilanobeachflorida.github.io/racksail/install/requirements/) has the rest.

To try the panel without a server, `racksail dev` runs the panel, the agent and the edge on your own computer, with every module, against a simulated Debian 13 server. [Try it without a server](https://vilanobeachflorida.github.io/racksail/getting-started/try-without-a-server/) shows how.

## Principles

1. **Desired state, not scripts.** Racksail stores what should exist, and the agent keeps the machine matching it.
2. **systemd runs everything.** Sites, workers and scheduled jobs are units, slices, sockets and timers.
3. **The panel can go down; the sites can't.** Nothing a visitor reaches depends on the panel process.
4. **Nothing runs until it's needed.** No software, ports or processes until something needs them.
5. **One change pipeline.** Every change, from any source, is validated, previewed, applied and recorded the same way, and can be undone.
6. **Free and open source, all of it.** Anything that isn't is labelled and never installed by default.
7. **Plain, fast and honest.** Every change is previewed, and every error says what happened and what to do next.

## Documentation

The documentation is at [vilanobeachflorida.github.io/racksail](https://vilanobeachflorida.github.io/racksail/), built from [docs/site](docs/site). Good places to start:

- [A tour of the panel](https://vilanobeachflorida.github.io/racksail/getting-started/panel-tour/)
- [What a server needs](https://vilanobeachflorida.github.io/racksail/install/requirements/) and the ways to install
- [The modules](https://vilanobeachflorida.github.io/racksail/modules/overview/), one page each
- [Moving from another panel](https://vilanobeachflorida.github.io/racksail/migration/overview/)
- [The API reference](https://vilanobeachflorida.github.io/racksail/api/reference/), generated from [spec/openapi.json](spec/openapi.json)
- [Add-ons](https://vilanobeachflorida.github.io/racksail/addons/overview/) and [recipes](https://vilanobeachflorida.github.io/racksail/recipes/overview/), to extend Racksail

## Development

You need Go 1.27, Node.js 22.23.4 or later with npm (24.15 or later on Node.js 24), git and make, on macOS or Linux. `make check` also needs Python 3.11 or later for the Python add-on SDK's tests and PHP 8.1 or later for the FOSSBilling server manager's. No root and no Debian server are needed: `racksail dev` simulates one.

```sh
git clone https://github.com/vilanobeachflorida/racksail.git
cd racksail
make dev
```

`make dev` starts the panel on http://127.0.0.1:7070 and the UI dev server with hot reload on http://127.0.0.1:5173. Other targets:

| Command | What it does |
|---|---|
| `make check` | What a pull request must pass: formatting, vet and staticcheck, builds for darwin and Linux, the Go tests, the UI's checks and build, the tests of the add-on SDKs, the official add-ons and the FOSSBilling server manager, and the end-to-end suites' own tools. CI also runs the Go tests with the race detector, the end-to-end suites, the resource and performance budgets and the dependency checks, and builds the docs |
| `make build` | Builds the UI and `bin/racksail` with the UI embedded |
| `make gen` | Regenerates the OpenAPI documents and the UI's generated types and theme |
| `make docs` | Builds the documentation site |
| `make help` | Lists every target |

[Developing Racksail](https://vilanobeachflorida.github.io/racksail/architecture/development/) has the rest, including how to take the screenshots above again. How the code is organized and how to add to it is in [docs/architecture/internals.md](docs/architecture/internals.md). The rest of [docs/architecture/](docs/architecture/) describes how Racksail is built and why.

## Contributing

Contributions are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) to get started, and the [code of conduct](CODE_OF_CONDUCT.md). [Translations](https://vilanobeachflorida.github.io/racksail/community/translations/) explains how the panel is translated: in Weblate once the project's server is running, and as pull requests until then. Report security problems privately as described in [SECURITY.md](SECURITY.md). How the project is run is in [GOVERNANCE.md](GOVERNANCE.md).

## License

Racksail is licensed under the [GNU Affero General Public License v3.0 or later](LICENSE). Recipes in the official catalog are licensed under [MIT](catalog/LICENSE), and the documentation under [CC BY 4.0](docs/LICENSE). The name and logo are looked after as described in [GOVERNANCE.md](GOVERNANCE.md).
