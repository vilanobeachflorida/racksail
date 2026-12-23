---
title: "Developing Racksail"
description: "Build, test and run Racksail from source."
---

Racksail builds and runs on macOS and Linux without root and without a Debian server: `racksail dev` simulates one. This page covers the everyday commands; [docs/architecture/internals.md](https://github.com/vilanobeachflorida/racksail/blob/main/docs/architecture/internals.md) explains how the code fits together and where to add things.

## What you need

- Go 1.27
- Node.js 22.23.4 or later with npm (24.15 or later on Node.js 24)
- git and make
- Python 3.11 or later, for the Python add-on SDK's tests. macOS's own `python3` is 3.9, which is too old; `make check` uses the newest `python3.x` on your `PATH` that is new enough, or else one that uv or pyenv installed, or the one `PYTHON` names
- PHP 8.1 or later, for the tests of the FOSSBilling server manager in `integrations/fossbilling`; `make check` uses the `php` on your `PATH`, or the one `PHP` names

The product is pure Go with CGO turned off, so every binary cross-compiles from any machine.

## Run it

```sh
git clone https://github.com/vilanobeachflorida/racksail.git
cd racksail
make dev
```

`make dev` starts `racksail dev`, the panel, agent and edge in one process against a simulated server, on http://127.0.0.1:7070, and the UI's development server with hot reload on http://127.0.0.1:5173. Stopping make stops both. To run several checkouts side by side, give each its own addresses and data directory:

```sh
make dev DEV_ADDR=127.0.0.1:7170 DEV_EDGE_HTTP=127.0.0.1:0 DEV_EDGE_HTTPS=127.0.0.1:0 DEV_DATA=.dev-2
```

## Check your work

```sh
make check
```

It runs gofmt, go vet and staticcheck for macOS and Linux, builds for darwin, linux/amd64 and linux/arm64, and runs the Go tests, the UI's type check, lint, tests and build, the add-on SDKs' tests, the official add-ons' vet, staticcheck and tests, the FOSSBilling server manager's tests and the end-to-end suites' own tools. The UI's build holds the first screen to its bundle budget, 250 KB of code and styles compressed, and each module to budgets of its own, both compressed: what its rest loads with its words under 20 KB, and what each of its screens, cards, tabs and settings pages adds as it loads under 200 KB ([conventions](https://github.com/vilanobeachflorida/racksail/blob/main/docs/architecture/conventions.md)). The Go tests include the documentation's: every page written and in the sidebar, every link leading to a page, every image there with alternative text, the examples building and answering as the pages say, and the [settings file](../../install/settings/) and the [translation setup](../../community/translations/) matching the code. A pull request needs it to pass on Linux, on amd64 and arm64, and on macOS. CI also runs:

| Target | What it checks |
|---|---|
| `make test-race` | The Go tests with the race detector, which needs a C compiler |
| `make fuzz` | Every fuzz target, exploring new inputs for `FUZZ_TIME` each, or only `FUZZ_TARGET`, such as `catalog/tool:FuzzCheckSVG`; `make fuzz-list` lists them. CI fuzzes each for five minutes once a day, in a job of its own, and an input that fails is saved in the package's `testdata/fuzz` for `go test` to replay |
| `make gen-check` | That the generated files match what `make gen` writes |
| `make licenses` | That every Go module and npm package is under a license approved by the Open Source Initiative and compatible with AGPL-3.0-or-later |
| `make vulncheck` | Known vulnerabilities, with govulncheck for the Go code and osv-scanner for every lockfile; advisories that don't affect Racksail are listed with their reasons in `packaging/osv-scanner.toml` |
| `make debcheck` | That Debian 13 has every package the modules, the installer and the code install, on amd64 and arm64, read from Debian's package lists and those of PostgreSQL's and PHP's repositories, and that a server can get whatever the packages from those two need. The tests go by a record of the lists, which `go run ./packaging/debcheck update` writes; run it after naming a new package |
| `make docs` | That this site builds |
| `make catalog-check` | Every item of the official catalog |
| `make e2e-local` | The end-to-end suites against `racksail dev`; CI also compares every screen with its visual baseline |
| `make e2e-journeys` | What people do with the panel from start to finish, from the first-boot wizard to a migration, each journey against a `racksail dev` of its own |
| `make e2e-pseudo` | Every screen in the pseudo-locales en-XA and ar-XB: text that skipped the message catalogs, layouts that can't take longer text, and right-to-left layouts that don't mirror |
| `make budgets` | `racksail dev` against its budgets, filled with realistic data with every module off but the network, with web hosting on, and with every module on: each start within 5 seconds, every list and get of the API within 100 ms at the 95th percentile, and on Linux, idle memory under 100, 250 and 500 MiB. The report and the panel's logs go to `build/budgets/` |
| `make ci-lint` | The workflows, with actionlint, and the shell scripts, with shellcheck |

The budgets harness is in `test/budgets`; [test/README.md](https://github.com/vilanobeachflorida/racksail/blob/main/test/README.md#budgets) says what each scenario holds and how each budget is measured.

Every release also runs `make ai-eval`, the assistant's scripted scenarios for each size of model, and goes out only when they pass. `make ai-eval-live` asks a real model the same kind of questions; `make help` says what it needs.

Pull requests also need every commit signed off, which CI checks; see [Contributing](../../community/contributing/).

## Generated files

Some files are generated from the code and committed: the OpenAPI documents in `spec/`, the UI's API types, its theme CSS and the built-in themes it offers, the built-in themes' `theme.yaml` in the catalog, and the logo, icons and terminal marks drawn from the artwork in `brand/gen`. After changing an API operation, an agent operation, the add-on protocol, a built-in theme or the artwork, run `make gen` and commit the result. Tests fail when they drift.

Renderers have golden files in `testdata/` directories. After an intended change to what they render, rewrite them with `go test ./path/to/package -update` and review the difference.

## Screenshots in the documentation

The screenshots on this site and in the README are of `racksail dev`, taken with Playwright by `docs/site/screenshots/take.mjs`. When the screens they show change, take them again on a fresh simulated server, look them over and commit them:

```sh
make build
bin/racksail dev --fresh --data .dev-docs
```

and in another terminal:

```sh
npm --prefix test/e2e ci             # the end-to-end suites' Playwright, which the script uses
npm --prefix test/e2e run browsers   # Chromium for Playwright, once
npm --prefix docs/site run screenshots
```

The script first gives the simulated server something to show, through the API: three customers' accounts, each with a DNS zone, sites deployed from the demo repository, mail and databases, and a nightly backup of it all that has run once. Then it writes each screen to `docs/site/src/assets/screenshots/`, at 1440 by 900 in US English, and the picture GitHub and link previews show to `docs/site/public/social.png`, at 1280 by 640, with the home screen in the dark appearance. A whole run takes several minutes, because the monitoring screenshot waits until there are a few minutes of readings to chart. Names after `--` take only those screenshots, such as `npm --prefix docs/site run screenshots -- command-bar social`. For a panel on another address, set `RACKSAIL_DOCS_PANEL`, such as `http://127.0.0.1:7170`. A page shows a screenshot as a Markdown image with a path relative to the page, and the build makes the copies the site serves. The site's tests check that every image a page or the README shows is there and has alternative text that says what it shows, and that every screenshot is shown somewhere and is one the script takes.

## End-to-end tests

The browser and API suites live in [test/](https://github.com/vilanobeachflorida/racksail/tree/main/test).

```sh
npm --prefix test/e2e ci
npm --prefix test/e2e run browsers   # Chromium for Playwright, once
make e2e-local
```

`make e2e-local` builds the binary with the UI, starts `racksail dev` on 127.0.0.1:7170, runs both suites against it and stops it. To work on browser tests, run `npx playwright test --ui` in `test/e2e`.

Besides each module's flows, the browser suite holds every panel to the rules in the [conventions](https://github.com/vilanobeachflorida/racksail/blob/main/docs/architecture/conventions.md): every screen meets WCAG 2.2 AA as far as axe can tell, on a desktop and on a phone: the first screen, each one the navigation reaches, a module's included, the panel's own screens, such as jobs, events, changes and a kind's list and form, and the page for addresses that don't exist. The first screen also loads within the bundle budget of 250 KB of code and styles, compressed, which `npm run build` checks too. A module's tests run axe the same way on what the navigation doesn't reach, such as a detail page or a dialog. The generic screens' flows create a webhook through its form and change preview, edit it, undo the edit from its notification and from its history, run its actions from the command bar, find it on the home screen among what needs attention once its deliveries keep failing, and delete it.

In CI, the suite also compares every screen with a screenshot from before, so a change that moves or restyles something shows up for review. The baselines are rendered on CI's Linux runner: when you change screens on purpose, run the **Screenshots** workflow on your branch, which commits the new ones, and check them in the pull request. There are no baselines in the repository yet: until a maintainer runs the workflow on `main` and reviews what it commits, CI compares no screens and says so in a warning. `make e2e-pseudo` shows every screen in two pseudo-locales, an accented one a third longer than English and a right-to-left one, and fails on text that didn't come from a message catalog, on text that doesn't fit, and on layouts that don't mirror right to left. [test/README.md](https://github.com/vilanobeachflorida/racksail/blob/main/test/README.md) has the details of both.

`make e2e-journeys` runs the journeys, which CI runs too: what people do with the panel from start to finish, from the first-boot wizard with each profile and each way of signing in to sites, mail, databases, containers, VMs, storage, backups, migrations from a CWP and an Unraid server, and the assistant proposing a change. Each journey starts a `racksail dev` of its own with a fresh data directory, so journeys run side by side and none sees what another did. The test README says how they reach what the simulated server can't, such as the catalog's downloads and a model to answer the assistant.

On Linux with KVM, the QEMU harness installs Racksail from the ISO onto a virtual machine, waits for it to set itself up, checks that Racksail's own services idle within the memory budget, 100 MiB with every module off, and runs the same suites against the real thing:

```sh
make cross iso
make e2e E2E_FLAGS="-firmware secureboot"
```

It also sets up Debian's cloud image the ways people set up a server they already have, by converting it or by installing the Debian package, and tests upgrades: it installs an earlier release's package, upgrades it to a new one and checks that the server comes back on the new version with its state.

```sh
make cross deb cloud-image
go run ./test/qemu -cloud-image build/cloud/debian-13-genericcloud-amd64.qcow2 \
  -deb dist/racksail_0.0.0-dev_amd64.deb -version 0.0.0-dev
```

CI runs every installation every night. New versions of the Go modules are merged without anyone looking at them, so a pull request that changes `go.mod` runs the quickest installation too, the Debian package's. No release is published until servers on the previous release of its channel, and on the newest stable release, upgrade to it in this test, and one that runs an earlier release from a USB stick has updated itself to it. With `-app` the harness tries an item of the catalog on the server it sets up, as a workflow does with [every new version](../../recipes/testing/#new-versions) before the catalog offers it.

## The ISO and packages

| Target | Builds |
|---|---|
| `make build` | The UI and `bin/racksail` for this machine |
| `make cross` | `bin/racksail-linux-amd64` and `bin/racksail-linux-arm64`, with the UI |
| `make deb` | The Debian packages, into `dist/` |
| `make iso` | The installer ISO with live-build, in a Debian 13 container with Docker or Podman; `ISO_ARCH=arm64` and `ISO_VARIANT=firmware` choose the others |
| `make usb` | The image a server runs from a USB stick with, in a Debian 13 container too; `USB_FLAGS=--firmware` makes the one with non-free firmware as well |
| `make catalog` | The official catalog's index, unsigned, into `bin/catalog/` |
| `make release VERSION=1.2.3` | Everything a release publishes, into `dist/`, unsigned |

Releases are signed and published by CI, never from a laptop: tag `v1.2.3` on `main` and the release workflow builds, signs and publishes it. Pre-releases are tagged `v1.3.0-beta.1` or `v1.3.0-rc.1`, and nightly builds come from `main` every day, named to sort between the releases around them, such as `1.3.0-alpha.nightly.20261015.42` before the first beta. A stable release becomes GitHub's latest release, which `releases/latest/download/install.sh` serves, only when it is the newest one, not when it patches an older release line.

## Where things are

| Path | Holds |
|---|---|
| `cmd/racksail/` | The binary and its roles |
| `internal/` | The core: store, change pipeline, agent, system adapters, API, hooks and the rest |
| `modules/<id>/` | One package per module |
| `ui/` | The web UI |
| `brand/` | The logo, icons and terminal marks, and the program that draws them |
| `spec/` | The OpenAPI documents and the JSON Schemas of the files people write |
| `catalog/` | The official catalog and the tool that checks and signs it |
| `sdk/` | The add-on SDKs for Go, TypeScript and Python |
| `iso/` | The installer image's live-build configuration and boot branding |
| `packaging/` | The install script, the Debian package, cloud-init examples and the release tooling |
| `test/` | The end-to-end suites, the QEMU harness and shared fixtures |
| `docs/` | The architecture documents and this site |
