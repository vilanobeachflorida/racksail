# Official catalog

This directory is for what the marketplace module offers: apps, runtimes, services, stacks, DNS templates, automations, tuning presets, assistant models, themes and add-ons. Unlike the rest of the repository, the items in it are licensed under the [MIT license](LICENSE). The commands in [tool/](tool/) and [updates/](updates/) are part of Racksail's code and licensed under AGPL-3.0-or-later like the rest of it.

Panels never read this directory directly. CI builds an index of it, signs the index and publishes it. A panel with the marketplace module on fetches the index daily, checks the signature and offers what it lists; with the module off, it never fetches anything.

## Layout

One directory per item, named by the item's id and grouped by kind:

| Directory | For |
|---|---|
| [apps/](apps/) | Apps, such as WordPress or Nextcloud |
| [runtimes/](runtimes/) | PHP, Node.js, Python and other runtimes |
| [services/](services/) | Database engines and other shared services |
| [stacks/](stacks/) | Combinations of apps, runtimes and services |
| [dns-templates/](dns-templates/) | Records for mail providers and other services |
| [automations/](automations/) | Ready-made workflows |
| [tuning-presets/](tuning-presets/) | Settings for popular apps |
| [models/](models/) | Local models for the assistant |
| [themes/](themes/) | Themes and their assets |
| [addons/](addons/) | Add-ons |

Every item's directory holds its `recipe.yaml`, its icon and any file the recipe refers to. A theme's directory also holds the theme itself, `theme.yaml` with its fonts and images, and an add-on's holds its manifest, `addon.yaml`. The README in each kind's directory says what its items create and the rules particular to them.

Next to the kind directories are [maintenance.yaml](maintenance.yaml), which marks items as featured, broken or unmaintained, and [keys/](keys/), which holds the public key the index is signed with.

## Rules

- Recipes are checked against [spec/schemas/recipe.schema.json](../spec/schemas/recipe.schema.json), themes against [theme.schema.json](../spec/schemas/theme.schema.json) and add-on manifests against [addon.schema.json](../spec/schemas/addon.schema.json), by the same code the panel uses to read them.
- An item's id is unique across the whole catalog and is the name of its directory. A theme's or add-on's id, version and license are the same in its recipe and in its package.
- Every item names its maintainers, at least one of them with a GitHub account, the license of the software it installs and its license class: open source, free to use or proprietary. An item labelled open source only installs software under licenses the Open Source Initiative approved. Nothing that isn't open source is ever installed by default.
- Every item has an icon, an SVG or PNG file in its directory. Icons can't contain scripts, event handlers, HTML elements or references to anything outside the file, in their style included: `url()` only to their own elements, and no `@import`, `image-set()` or other function that loads images. Style is checked as browsers read it, with comments gone and escapes decoded.
- Every item has at least one health check and an install test, as [extensibility.md](../docs/architecture/extensibility.md#catalogs) asks of every official recipe. Health checks probe what an item runs: `http`, `tcp`, `dns` and `tls` checks an address, `unit` a systemd unit. Items that run nothing of their own, such as DNS templates, automations, tuning presets, models and themes, use `resource` checks, which wait for a resource the recipe creates, named by its name, or for the installed item itself, named by the recipe's id, to be ready. The install test is `tests.timeoutSeconds`, and in `tests.inputs` a value for every input the recipe requires: it installs the item with those inputs on a fresh server and runs its health checks. Recipes whose tests keep failing are marked broken, and unmaintained ones are eventually hidden.
- Downloads are pinned and verified against checksums or signatures. New versions wait a few days and are tried on a server before the catalog offers them, as [Updates](#updates) says.
- Secrets a recipe asks for, such as an admin password, are inputs of type `password` or `secret`. They can only go into the secret fields of the resources the recipe creates, never into a plain field.
- An item has at most 64 files of at most 2 MiB each and 8 MiB in all. Symbolic links aren't allowed.

The full set of rules is in [docs/architecture/extensibility.md](../docs/architecture/extensibility.md#catalogs).

## Checking your changes

```sh
make catalog-check                   # check every item
go run ./catalog/tool validate       # the same, from the repository's root
go run ./catalog/tool pin -write catalog/apps/wordpress-site   # refresh checksums after changing a download
```

`make check` checks the catalog too, as part of the Go tests. The tool reports every problem it finds at once, with the file it's in. For the install test, it checks that `tests.inputs` gives every input the recipe requires a value the recipe accepts. Running the test itself, installing the item and checking its health, is the marketplace module's job, and `make check` does it on a simulated server for every app, stack, runtime, service and theme, as [Testing recipes](https://vilanobeachflorida.github.io/racksail/recipes/testing/#the-install-test) says.

## Updates

New versions of what the recipes install reach people without anyone seeing to it:

1. Each recipe marks the versions and images it names with a `# renovate:` comment. Renovate looks for newer ones every few hours, by the rules in [.github/renovate.json](../.github/renovate.json), and pushes a branch for each item that has any, such as `renovate/plex-in-the-catalog`.
2. Once the version has been out for five days, the [updates workflow](../.github/workflows/updates.yml) takes the branch up, as one that is withdrawn or fixed in a hurry mostly is by then. Some items have another every few days, which starts the wait again, so theirs ends after two weeks at the latest. The workflow writes the checksums of what the recipe downloads, and raises its `revision` when the version stays the same, as when only an image was built again.
3. It tries the update on a virtual server of its own. It installs the version people have, upgrades it and removes it, then installs the new version afresh, and checks each time that the containers keep running and the health checks pass ([Trying an app](../test/README.md#trying-an-app)).
4. What works goes on `main`, a commit for each item, if the tests that read the catalog pass with it, and the catalog is published.

An update that fails is tried again by the next runs, and after the third time an issue says what went wrong. The next version is tried by itself. A change the recipe needs for the new version goes on the update's branch, or on `main`; then run the workflow by hand with the item and **now**, which tries it again.

A new major version waits two weeks instead, and four at the latest, as more goes wrong with those and they may ask something of the people who run the app. The first version of a year counts as one for an app whose version starts with it. Like every upgrade, it's installed on a server only when someone there asks for it.

Nothing has to be ticked on Renovate's dependency dashboard. Whatever is ticked there is taken up by the next run, without the wait. For a security fix, run the workflow by hand with the item and **now**.

Images built again at the same version, and the newest commits of starter projects, come once a month. What no trial can install, such as cloudflared, which needs the token of a real tunnel, waits as long as a major version does and goes without one.

In a clone with Renovate's branches, `go run ./catalog/updates find` shows what waits and why.

To see whether what the catalog has now still installs, run the workflow by hand with **current**, for the items you name, with spaces between them, or for all of them. It tries each as it is and updates nothing, and the table on the run's page says which work. Add-ons and themes are left out: an add-on is built when the catalog is published, and a theme changes nothing on a server.

### What Racksail's modules install

Runtimes and database engines, such as PHP, Node.js and MySQL, aren't downloaded by recipes but by Racksail's modules. So are PHP's extensions from PECL, and the programs that a module needs for its own work, such as restic for backups. Their releases are in tables in the modules' code, with the checksums and sizes, and the catalog's items of the runtimes and engines are written from those. Renovate can't write them, so the [vendors workflow](../.github/workflows/vendors.yml) does. Every day it looks for a newer release of each line in the tables that its vendor still fixes, such as PHP 8.4. An extension has no lines, nor have most of the programs, so all their releases come. The workflow downloads the release's files and checks each one:

| Release | Checked against |
|---|---|
| PHP, MySQL, MariaDB, Composer, WP-CLI, PHP's mongodb extension | the vendor's signature of the file |
| Node.js, Bun, restic | the vendor's list of checksums, which it signs |
| Python | the Sigstore signature of the person who makes the line's releases |
| uv, llama.cpp | GitHub's attestation that the project's own workflow built the file |
| wsdd | its repository at the release's tag, which the author signs |
| PHP's other extensions, for which PECL has neither signatures nor checksums | the project's repository: everything in the package but its tests has to be a file that is there at the release's tag |
| Ruby, which signs nothing | the checksums on Ruby's website and where its downloads are, which have to agree |
| Deno, Headscale, Litestream and oha, which sign nothing | the checksum GitHub took when the file was uploaded |
| Percona Server, whose archives aren't signed | the checksum beside the file, as there is no other |

Whose signature counts and which repository is an extension's are pinned in [updates/vendors](updates/vendors), so it takes a person when a vendor gets a new key or a project moves.

From there it goes as above. A release that has been out for five days is tried on a virtual server, with a Racksail that has all the new ones. The trial installs the catalog's item that brings it. What has none gets an item made for the trial:

- What the builder makes, as the catalog's items [name the line alone](runtimes/README.md), and the trial has to name the release. An extension is built with the oldest and the newest PHP it's for.
- The modules' programs. Servers get their new releases by updating Racksail, so the trial does that on a server that has used the one before. Then the module does its work with the new one: restic restores the backups from before and makes more, for example, and Headscale's devices find each other again ([Programs that come with Racksail](../test/README.md#programs-that-come-with-racksail)).

What works goes on `main`, a commit for each line, with the items that change with it, and servers get it with Racksail's next release. The builder keeps the releases it had, as recipes may name them.

llama.cpp has several builds a day. Only those are taken that its project picks for a numbered release, which is about one every two weeks. A new major version, such as restic 1.0, waits as long as the catalog's do.

A release that fails is tried again every day, and after the third time an issue says what went wrong. When the release Racksail has now failed in the same trial, the issue says so too, since what is wrong may then be Racksail's own. A vendor's list that can't be read any more gets one, too. Until one works, the branch `vendors/php-8.4` has the release that failed, and its commit says why. For a security fix, or to try one again after a change to Racksail, run the workflow by hand with the line, such as `php-8.4`, `restic` or `pecl-redis`, and **now**. Some fail until a person decides: an extension's release may say it's for a PHP that it doesn't build with, as grpc 1.86.0 says of PHP 7.4, which the builder compiles with Debian 10's GCC 8 while grpc's code needs GCC 10. Then a person writes it into the builder's table for the lines it builds with.

New lines, such as the next version of PHP, are up to a person: they take more than a version and a checksum. So is the next minor version of Headscale. Its database has to go through each of those in turn and can't go back, and a server that went without Racksail's updates for a while would skip one.

The same workflow looks every day whether all that Racksail pins can still be downloaded, what the recipes download included, since vendors move their old releases or remove them. An issue lists what can't, and closes by itself.

To see whether the releases in the tables now are still what their vendors signed and still work, run the workflow by hand with **current**, for the lines you name or for all of them. It updates nothing.

In a clone, `go run ./catalog/updates find -vendors` puts the new releases into the tables there, and downloads them for that. GitHub answers 60 requests an hour, which is enough for a few lines, named with `-item`; for all of them, give it a token in `GH_TOKEN`. `go run ./catalog/updates links` looks for all the downloads.

## Maintenance flags

[maintenance.yaml](maintenance.yaml) lists ids under `featured`, and items under `broken` and `unmaintained` with a reason and the day it started:

```yaml
featured: [wordpress-site, nextcloud]
broken:
  - {id: magento-open-source, reason: The install test fails since 2.4.9., since: 2026-11-02}
unmaintained:
  - {id: joomla, reason: Its maintainer stepped down., since: 2026-06-01}
```

The index carries the flags to every panel. An item unmaintained for more than 180 days is left out of the index until someone takes it on.

## Publishing

On every change to `main`, CI checks the catalog and publishes it with `make catalog-publish`:

- `index.json`: every item with its kind, version, its recipe's revision, license class, requirements and flags, and every file it has with the file's size and SHA-256 checksum, in the oldest index format that holds them: format 2 once a recipe has a revision, which panels from before revisions refuse while they keep the last index they read, and format 1 otherwise
- `index.json.sig`: the Ed25519 signature of `index.json`, 64 bytes
- `catalog.tar.gz`: the index, its signature and every file it lists, at the paths it lists

The three files are attached to the `catalog` release on GitHub and pushed to the GitHub Container Registry as an OCI artifact. A panel fetches `index.json` and its signature and checks the signature with the official public key. It asks for each file it needs at the path the index lists, and from a catalog that doesn't serve it there, as the release can't, which holds files by name alone, it fetches the archive once and keeps every file of it the index lists. Every file is checked against the index. Mirrors only need to serve the three files.

Build the index locally without signing it:

```sh
make catalog                         # writes bin/catalog/ and bin/catalog.tar.gz
```

## Signing keys

The index is signed with an Ed25519 key. Its public half is [keys/official.pub](keys/), which panels trust for the official catalog; its private half is the `CATALOG_SIGNING_KEY` secret of the repository and never leaves CI. The publishing job refuses to sign with a key that doesn't match `keys/official.pub`. How the key is created and rotated is in [keys/README.md](keys/README.md).

Third-party catalogs work the same way with their own key. The catalog tool builds, signs and verifies any catalog laid out like this one:

```sh
go run ./catalog/tool keygen -private catalog.key -public catalog.pub
go run ./catalog/tool index -dir my-catalog -name my-catalog -key catalog.key -out public/ -archive public/catalog.tar.gz
go run ./catalog/tool verify -dir public/ -public catalog.pub
```

An admin adds a third-party catalog by its URL and the contents of its `.pub` file.
