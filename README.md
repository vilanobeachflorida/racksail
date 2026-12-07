<p align="center">
  <img src="brand/logo/racksail-logo.png" alt="Racksail" width="220">
</p>

<p align="center"><strong>Your server, your rules.</strong></p>

Racksail turns a Debian 13 server into a self-hosted platform for websites, email, DNS, apps, file storage, containers and virtual machines. You manage it from one web panel, the `racksail` command and an API. It's free and open source, all of it: no paid tiers, license keys, telemetry, ads or upgrade prompts.

![The panel's home screen: the icon rail on the left, the command bar at the top, and what needs attention on a new server](docs/site/src/assets/screenshots/home.png)

## Status

Racksail is in early development, and there is no stable release to install yet. The complete feature list for 1.0 is in [docs/architecture/features.md](docs/architecture/features.md).

You can try the panel without a server: `racksail dev` runs the panel, the agent and the edge on your own computer, with every module, against a simulated Debian 13 server. [Try it without a server](https://vilanobeachflorida.github.io/racksail/getting-started/try-without-a-server/) shows how.

## A look at the panel

| Every change shows what it will do before anything happens | A site, with what it uses right now |
|---|---|
| ![The preview of adding a DNS zone, with the records the DNS module adds to it, the change's risk and the disk it takes](docs/site/src/assets/screenshots/change-preview.png) | ![A site's overview: its state and domain, its memory, CPU and requests, its uptime and where its files live](docs/site/src/assets/screenshots/site.png) |
| **A signed DNS zone, with the records mail keeps in it** | **Modules, which install nothing until something needs them** |
| ![A DNS zone's records, signed with DNSSEC, with the mail records marked as kept for another resource](docs/site/src/assets/screenshots/dns-zone.png) | ![Settings, Modules: profiles that turn several modules on at once, and each module's state and the memory and disk it takes](docs/site/src/assets/screenshots/modules.png) |

## What it manages

- **Websites**: static, PHP, Node.js, Python, Ruby, Go and container sites, with deploys from Git, staging copies, per-site rules and automatic HTTPS
- **Email**: mail domains, mailboxes, aliases, spam filtering, deliverability checks and webmail
- **DNS**: zones and records with DNSSEC, templates for common mail providers, and secondary servers
- **Databases**: MariaDB, MySQL, Percona Server, PostgreSQL, Valkey and Memcached, side by side
- **Apps**: containers, compose stacks and a catalog of apps you install with a preview first
- **Virtual machines**: VMs and system containers through Incus, with consoles in the browser
- **Storage**: disks, pools, parity arrays, network shares and backups with restic
- **Hosting business**: plans, resellers, white-labelling and billing integration
- **Operations**: monitoring, analytics, automations, migrations from other panels, and several servers managed as one
- **An optional assistant** that works through the same API as you, with local models or a provider you choose

Each area is a module. Modules ship in the binary but install nothing, open no ports and run nothing until you use them.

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
